package server_test

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/misfitdev/floci-gws/internal/dwd"
	"github.com/misfitdev/floci-gws/internal/server"
)

type blockedResponseWriter struct {
	*httptest.ResponseRecorder
	started chan struct{}
	release chan struct{}
}

func (w *blockedResponseWriter) WriteHeader(status int) {
	close(w.started)
	<-w.release
	w.ResponseRecorder.WriteHeader(status)
}

func TestWorkspaceResponseWritesDoNotHoldSharedLocks(t *testing.T) {
	const domain = "example.test"
	const groups = "/admin/directory/v1/groups"
	const group = groups + "/response@example.test"
	const settings = "/groups/v1/groups/response@example.test"
	const snapshot = "/_floci/state"
	const control = "local-response-lock-test-control"

	for _, test := range []struct {
		name        string
		sqlite      bool
		enforcing   bool
		first       string
		path        string
		body        string
		status      int
		contains    string
		follow      string
		followURL   string
		followBody  string
		followValue string
	}{
		{
			name: "memory read remains a snapshot", first: http.MethodGet, path: settings,
			status: http.StatusOK, contains: `"name":"Original"`,
			follow: http.MethodPatch, followURL: group, followBody: `{"name":"Changed"}`, followValue: `"name":"Changed"`,
		},
		{
			name: "sqlite read remains a snapshot", sqlite: true, first: http.MethodGet, path: settings,
			status: http.StatusOK, contains: `"name":"Original"`,
			follow: http.MethodPatch, followURL: group, followBody: `{"name":"Changed"}`, followValue: `"name":"Changed"`,
		},
		{
			name: "sqlite mutation is committed before the response", sqlite: true,
			first: http.MethodPost, path: groups, body: `{"email":"response@example.test","name":"Committed"}`,
			status: http.StatusOK, contains: `"name":"Committed"`,
			follow: http.MethodGet, followURL: group, followValue: `"name":"Committed"`,
		},
		{
			name: "enforcing rejects before an independent control request", enforcing: true,
			first: http.MethodGet, path: groups, status: http.StatusUnauthorized,
			follow: http.MethodGet, followURL: snapshot, followValue: `"organization":"example.test"`,
		},
		{
			name: "serialized DWD grant response", enforcing: true,
			first: http.MethodGet, path: "/_floci/dwd/grants/123", status: http.StatusNotFound,
			follow: http.MethodGet, followURL: snapshot, followValue: `"organization":"example.test"`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			var path string
			if test.sqlite {
				path = filepath.Join(t.TempDir(), "workspace.db")
			}
			var auth *dwd.Config
			if test.enforcing {
				auth = &dwd.Config{AdminToken: control, TokenURL: "http://127.0.0.1/token"}
			}
			handler, closeStore, err := server.OpenWithAuth(t.Context(), domain, path, server.OIDCConfig{}, auth)
			if err != nil {
				t.Fatal(err)
			}
			defer closeStore()
			request := func(method, path, body string) *http.Request {
				r := httptest.NewRequest(method, path, strings.NewReader(body))
				if test.enforcing {
					r.Header.Set("Authorization", "Bearer "+control)
				}
				return r
			}
			if test.path == settings {
				recorder := httptest.NewRecorder()
				handler.ServeHTTP(recorder, request(http.MethodPost, groups, `{"email":"response@example.test","name":"Original"}`))
				if recorder.Code != http.StatusOK {
					t.Fatalf("seed group: HTTP %d: %s", recorder.Code, recorder.Body)
				}
			}
			writer := &blockedResponseWriter{
				ResponseRecorder: httptest.NewRecorder(), started: make(chan struct{}), release: make(chan struct{}),
			}
			first := request(test.first, test.path, test.body)
			if test.path == groups && test.enforcing {
				first.Header.Del("Authorization")
			}
			firstDone := make(chan struct{})
			go func() {
				handler.ServeHTTP(writer, first)
				close(firstDone)
			}()
			release := sync.OnceFunc(func() { close(writer.release) })
			defer func() {
				release()
				<-firstDone
			}()
			select {
			case <-writer.started:
			case <-time.After(5 * time.Second):
				t.Fatal("first response did not reach the writer")
			}
			followDone := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				recorder := httptest.NewRecorder()
				handler.ServeHTTP(recorder, request(test.follow, test.followURL, test.followBody))
				followDone <- recorder
			}()
			select {
			case recorder := <-followDone:
				if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), test.followValue) {
					t.Errorf("concurrent request: HTTP %d: %s", recorder.Code, recorder.Body)
				}
			case <-time.After(5 * time.Second):
				release()
				<-followDone
				t.Fatal("second request could not finish while the first writer was blocked")
			}
			release()
			<-firstDone
			if writer.Code != test.status || !strings.Contains(writer.Body.String(), test.contains) {
				t.Errorf("first response: HTTP %d: %s", writer.Code, writer.Body)
			}
		})
	}
}
