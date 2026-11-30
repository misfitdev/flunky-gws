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
	"os"
	"os/signal"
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
	oidc := server.OIDCConfig{Issuer: os.Getenv("FLOCI_GWS_OIDC_ISSUER")}
	if raw := os.Getenv("FLOCI_GWS_OIDC_CLIENTS"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &oidc.Clients); err != nil {
			return errors.New("FLOCI_GWS_OIDC_CLIENTS must be a JSON array of client registrations")
		}
	}
	startupCtx, cancelStartup := context.WithTimeout(context.Background(), 10*time.Second)
	handler, closeStore, err := server.OpenWithAuth(startupCtx, os.Getenv("FLOCI_GWS_DOMAIN"), path, oidc, delegation)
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
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			slog.Error("graceful shutdown failed", "error", err)
		}
	}()
	slog.Info("listening", "addr", addr, "auth_mode", modeAuth)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func checkHealth() error {
	client := &http.Client{Timeout: 2 * time.Second}
	addr := os.Getenv("FLOCI_GWS_ADDR")
	if addr == "" {
		addr = ":4590"
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid FLOCI_GWS_ADDR: %w", err)
	}
	request, err := http.NewRequest(http.MethodGet, "http://127.0.0.1:"+port+"/healthz", nil)
	if err != nil {
		return err
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("health check returned %s", response.Status)
	}
	return nil
}
