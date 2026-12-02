package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/misfitdev/floci-gws/internal/dwd"
	"github.com/misfitdev/floci-gws/internal/server"
)

func main() {
	healthcheck := flag.Bool("healthcheck", false, "check the local HTTP health endpoint")
	flag.Parse()
	if *healthcheck {
		if err := checkHealth(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if err := run(); err != nil {
		slog.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	modeAuth := os.Getenv("FLOCI_GWS_AUTH_MODE")
	dwdURL, dwdAdmin := os.Getenv("FLOCI_GWS_DWD_TOKEN_URL"), os.Getenv("FLOCI_GWS_DWD_ADMIN_TOKEN")
	var delegation *dwd.Config
	switch modeAuth {
	case "local":
		if dwdURL != "" || dwdAdmin != "" {
			return errors.New("DWD configuration requires FLOCI_GWS_AUTH_MODE=enforcing")
		}
	case "enforcing":
		delegation = &dwd.Config{TokenURL: dwdURL, AdminToken: dwdAdmin}
	default:
		return errors.New("FLOCI_GWS_AUTH_MODE must be local or enforcing")
	}
	addr := os.Getenv("FLOCI_GWS_ADDR")
	if addr == "" {
		addr = ":4590"
	}
	mode := os.Getenv("FLOCI_GWS_STORAGE_MODE")
	if mode == "" {
		mode = "memory"
	}
	var path string
	switch mode {
	case "memory":
	case "sqlite":
		path = os.Getenv("FLOCI_GWS_DB_PATH")
		if path == "" {
			return errors.New("FLOCI_GWS_DB_PATH is required in sqlite mode")
		}
	default:
		return errors.New("FLOCI_GWS_STORAGE_MODE must be memory or sqlite")
	}
	var options []server.Option
	switch os.Getenv("FLOCI_GWS_MEMORY_ROLLBACK") {
	case "", "on":
	case "off":
		options = append(options, server.WithoutMemoryRollback())
	default:
		return errors.New("FLOCI_GWS_MEMORY_ROLLBACK must be on or off")
	}
	oidc := server.OIDCConfig{Issuer: os.Getenv("FLOCI_GWS_OIDC_ISSUER")}
	if raw := os.Getenv("FLOCI_GWS_OIDC_CLIENTS"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &oidc.Clients); err != nil {
			return errors.New("FLOCI_GWS_OIDC_CLIENTS must be a JSON array of client registrations")
		}
	}
	startupCtx, cancelStartup := context.WithTimeout(context.Background(), 10*time.Second)
	handler, closeStore, err := server.OpenWithAuth(startupCtx, os.Getenv("FLOCI_GWS_DOMAIN"), path, oidc, delegation, options...)
	cancelStartup()
	if err != nil {
		return fmt.Errorf("initialize state: %w", err)
	}
	defer func() {
		if err := closeStore(); err != nil {
			slog.Error("close state", "error", err)
		}
	}()
	srv := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	slog.Info("listening", "addr", addr, "auth_mode", modeAuth)
	return serveHTTP(ctx, srv, srv.ListenAndServe)
}

// Both cancellation and a listener failure drain requests before the caller
// can close the backing store.
func serveHTTP(ctx context.Context, srv *http.Server, serve func() error) error {
	var admission sync.Mutex
	var active sync.WaitGroup
	handler := srv.Handler
	accepting := true
	srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		admission.Lock()
		if !accepting {
			admission.Unlock()
			http.Error(w, "server is shutting down", http.StatusServiceUnavailable)
			return
		}
		active.Add(1)
		admission.Unlock()
		defer active.Done()
		handler.ServeHTTP(w, r)
	})
	served := make(chan struct{})
	drained := make(chan error, 1)
	go func() {
		select {
		case <-ctx.Done():
		case <-served:
		}
		admission.Lock()
		accepting = false
		admission.Unlock()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err := srv.Shutdown(shutdownCtx)
		if err != nil {
			err = errors.Join(err, srv.Close())
		}
		active.Wait()
		drained <- err
	}()
	serveErr := serve()
	close(served)
	if errors.Is(serveErr, http.ErrServerClosed) && ctx.Err() != nil {
		serveErr = nil
	}
	return errors.Join(serveErr, <-drained)
}

func checkHealth() error {
	target, err := healthURL(os.Getenv("FLOCI_GWS_ADDR"))
	if err != nil {
		return err
	}
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	client := &http.Client{Timeout: 2 * time.Second, Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Get(target)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("health check returned %s", response.Status)
	}
	return nil
}

func healthURL(addr string) (string, error) {
	if addr == "" {
		addr = ":4590"
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", fmt.Errorf("invalid FLOCI_GWS_ADDR: %w", err)
	}
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	target := url.URL{Scheme: "http", Host: net.JoinHostPort(host, port), Path: "/healthz"}
	return target.String(), nil
}
