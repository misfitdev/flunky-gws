package server_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/misfitdev/floci-gws/internal/dwd"
	"github.com/misfitdev/floci-gws/internal/server"
	directory "google.golang.org/api/admin/directory/v1"
)

type blockedRequestBody struct {
	io.Reader
	started chan struct{}
	release chan struct{}
}

type unreadableBody struct{ t *testing.T }

func (b unreadableBody) Read([]byte) (int, error) {
	b.t.Error("authorization failure read the request body")
	return 0, io.EOF
}

func TestEnforcingAuthorizesBeforeReadingProtectedBodies(t *testing.T) {
	handler, closeStore, err := server.OpenWithAuth(t.Context(), "example.test", "", server.OIDCConfig{},
		&dwd.Config{AdminToken: dwdAdminSecret, TokenURL: "http://127.0.0.1/token"})
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore()
	for _, path := range []string{"/admin/directory/v1/groups", "/_floci/state"} {
		for _, bearer := range []string{"", "Bearer invalid-local-token"} {
			req := httptest.NewRequest(http.MethodPost, path, unreadableBody{t})
			if bearer != "" {
				req.Header.Set("Authorization", bearer)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			if response.Code != http.StatusUnauthorized {
				t.Errorf("%s returned HTTP %d: %s", path, response.Code, response.Body)
			}
		}
	}
}

func (b *blockedRequestBody) Read(dst []byte) (int, error) {
	select {
	case <-b.started:
	default:
		close(b.started)
	}
	<-b.release
	return b.Reader.Read(dst)
}

func TestSlowWorkspaceBodyDoesNotHoldRequestLock(t *testing.T) {
	handler, closeStore, err := server.HandlerForOrganizationSQLite("example.test", filepath.Join(t.TempDir(), "workspace.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore()
	body := &blockedRequestBody{
		Reader:  strings.NewReader(`{"email":"new@example.test","name":"New"}`),
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	const groups = "/admin/directory/v1/groups"
	postDone := make(chan int, 1)
	go func() {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, groups, body))
		postDone <- w.Code
	}()
	defer func() {
		close(body.release)
		if code := <-postDone; code != http.StatusOK {
			t.Errorf("POST returned %d", code)
		}
	}()
	select {
	case <-body.started:
	case <-time.After(5 * time.Second):
		t.Fatal("POST did not reach its request body")
	}
	readDone := make(chan int, 1)
	go func() {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, groups+"?domain=example.test", nil))
		readDone <- w.Code
	}()
	select {
	case code := <-readDone:
		if code != http.StatusOK {
			t.Fatalf("GET returned %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("GET could not proceed while the mutation body was incomplete")
	}
}

func TestEnforcingRechecksAuthorizationAfterUpload(t *testing.T) {
	test := httptest.NewUnstartedServer(nil)
	base := "http://" + test.Listener.Addr().String()
	handler, closeStore, err := server.OpenWithAuth(t.Context(), "example.test", "", server.OIDCConfig{},
		&dwd.Config{AdminToken: dwdAdminSecret, TokenURL: base + "/token"})
	if err != nil {
		test.Close()
		t.Fatal(err)
	}
	defer closeStore()
	test.Config.Handler = handler
	test.Start()
	defer test.Close()
	cfg := dwdServer{t: t, base: base, control: dwdAdminSecret}
	cfg.seedAdmin()
	key := newDWDKey(t)
	cfg.write(http.MethodPut, dwdGrantPath, cfg.control, grantFor(t, key), http.StatusOK)
	bearer := cfg.token(key, dwdAdminEmail, directory.AdminDirectoryGroupScope)

	body := &blockedRequestBody{
		Reader:  strings.NewReader(`{"email":"must-not-commit@example.test","name":"Must not commit"}`),
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	const groups = "/admin/directory/v1/groups"
	release := sync.OnceFunc(func() { close(body.release) })
	defer release()
	done := make(chan int, 1)
	go func() {
		r := httptest.NewRequest(http.MethodPost, groups, body)
		r.Header.Set("Authorization", "Bearer "+bearer)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		done <- w.Code
	}()
	select {
	case <-body.started:
	case status := <-done:
		t.Fatalf("valid credential rejected before upload: HTTP %d", status)
	case <-time.After(5 * time.Second):
		t.Fatal("valid upload did not reach its body")
	}
	cfg.write(http.MethodDelete, dwdGrantPath, cfg.control, nil, http.StatusNoContent)
	release()
	select {
	case status := <-done:
		if status != http.StatusUnauthorized {
			t.Fatalf("request continued after grant revocation: HTTP %d", status)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("revoked request did not finish")
	}
	snapshot := cfg.write(http.MethodGet, "/_floci/state", cfg.control, nil, http.StatusOK)
	if strings.Contains(string(snapshot), "must-not-commit@example.test") {
		t.Fatal("revoked request changed state")
	}
}
