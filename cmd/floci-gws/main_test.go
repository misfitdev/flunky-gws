package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestHealthCheckRequiresDirectOK(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			http.Redirect(w, r, "/other", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	t.Setenv("FLOCI_GWS_ADDR", strings.TrimPrefix(srv.URL, "http://"))
	if err := checkHealth(); err == nil || !strings.Contains(err.Error(), "302") {
		t.Fatalf("health check treated redirect as success: %v", err)
	}
	got, err := healthURL("[fe80::1%test0]:4590")
	if err != nil || got != "http://[fe80::1%25test0]:4590/healthz" {
		t.Fatalf("scoped health URL: %q (%v)", got, err)
	}
}

func TestGracefulShutdownWaitsForActiveRequest(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started, release, shutdown := make(chan struct{}), make(chan struct{}), make(chan struct{})
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		_, _ = io.WriteString(w, "drained")
	})}
	srv.RegisterOnShutdown(func() { close(shutdown) })
	serverDone := make(chan error, 1)
	go func() { serverDone <- serveHTTP(ctx, srv, func() error { return srv.Serve(listener) }) }()
	clientDone := make(chan error, 1)
	go func() {
		client := &http.Client{Timeout: 5 * time.Second}
		res, err := client.Get("http://" + listener.Addr().String())
		if err == nil {
			defer res.Body.Close()
			var body []byte
			body, err = io.ReadAll(res.Body)
			if err == nil && (res.StatusCode != http.StatusOK || string(body) != "drained") {
				err = fmt.Errorf("response %d %q", res.StatusCode, body)
			}
		}
		clientDone <- err
	}()
	select {
	case <-started:
	case err := <-clientDone:
		t.Fatalf("client completed before the handler started: %v", err)
	}
	cancel()
	<-shutdown
	select {
	case err := <-serverDone:
		close(release)
		t.Fatalf("server returned before the handler drained: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if err := <-clientDone; err != nil {
		t.Fatal(err)
	}
	if err := <-serverDone; err != nil {
		t.Fatal(err)
	}
}

func TestListenerFailureDrainsActiveRequest(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	started, release, shutdown := make(chan struct{}), make(chan struct{}), make(chan struct{})
	releaseHandler := sync.OnceFunc(func() { close(release) })
	defer releaseHandler()
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		_, _ = io.WriteString(w, "drained after listener failure")
	})}
	srv.RegisterOnShutdown(func() { close(shutdown) })
	serverDone := make(chan error, 1)
	go func() { serverDone <- serveHTTP(t.Context(), srv, func() error { return srv.Serve(listener) }) }()
	clientDone := make(chan error, 1)
	go func() {
		client := &http.Client{Timeout: 5 * time.Second}
		res, err := client.Get("http://" + listener.Addr().String())
		if err == nil {
			defer res.Body.Close()
			var body []byte
			body, err = io.ReadAll(res.Body)
			if err == nil && (res.StatusCode != http.StatusOK || string(body) != "drained after listener failure") {
				err = fmt.Errorf("response %d %q", res.StatusCode, body)
			}
		}
		clientDone <- err
	}()
	select {
	case <-started:
	case err := <-clientDone:
		t.Fatalf("client completed before the handler started: %v", err)
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-shutdown:
	case err := <-serverDone:
		t.Fatalf("listener failure returned before shutdown: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("listener failure did not start shutdown")
	}
	select {
	case err := <-serverDone:
		t.Fatalf("listener failure returned while the handler was active: %v", err)
	default:
	}
	releaseHandler()
	if err := <-clientDone; err != nil {
		t.Fatal(err)
	}
	if err := <-serverDone; !errors.Is(err, net.ErrClosed) {
		t.Fatalf("expected listener error after draining, got %v", err)
	}
}

func TestRunRejectsInvalidMemoryRollback(t *testing.T) {
	t.Setenv("FLOCI_GWS_AUTH_MODE", "local")
	t.Setenv("FLOCI_GWS_DWD_TOKEN_URL", "")
	t.Setenv("FLOCI_GWS_DWD_ADMIN_TOKEN", "")
	t.Setenv("FLOCI_GWS_STORAGE_MODE", "memory")
	t.Setenv("FLOCI_GWS_DOMAIN", "example.test")
	t.Setenv("FLOCI_GWS_MEMORY_ROLLBACK", "maybe")
	if err := run(); err == nil || !strings.Contains(err.Error(), "FLOCI_GWS_MEMORY_ROLLBACK") {
		t.Fatalf("run() = %v, want FLOCI_GWS_MEMORY_ROLLBACK error", err)
	}
}
