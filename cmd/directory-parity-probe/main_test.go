package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/misfitdev/floci-gws/internal/server"
	directory "google.golang.org/api/admin/directory/v1"
)

func TestOfficialDirectoryRecordedLiveContract(t *testing.T) {
	read := func(path string) []map[string]any {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var result []map[string]any
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			var item map[string]any
			if err := json.Unmarshal([]byte(line), &item); err != nil {
				t.Fatal(err)
			}
			// The live tenant has automatic secondary-domain aliases. This
			// emulator intentionally models one configured primary domain.
			if response, ok := item["response"].(map[string]any); ok {
				delete(response, "nonEditableAliases")
			}
			result = append(result, item)
		}
		return result
	}
	expected := read("../../docs/fixtures/directory-parity-live.jsonl")
	for _, mode := range []string{"memory", "sqlite"} {
		t.Run(mode, func(t *testing.T) {
			var srv *httptest.Server
			if mode == "memory" {
				handler, err := server.HandlerForOrganization("example.test")
				if err != nil {
					t.Fatal(err)
				}
				srv = httptest.NewServer(handler)
			} else {
				handler, closeStore, err := server.HandlerForOrganizationSQLite("example.test", filepath.Join(t.TempDir(), "state.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer closeStore()
				srv = httptest.NewServer(handler)
			}
			defer srv.Close()
			path := filepath.Join(t.TempDir(), "local.jsonl")
			if err := run("local", srv.URL, path); err != nil {
				t.Fatal(err)
			}
			actual := read(path)
			if len(actual) != len(expected) {
				t.Fatalf("case counts: actual=%d expected=%d", len(actual), len(expected))
			}
			for i := range expected {
				if !reflect.DeepEqual(expected[i], actual[i]) {
					t.Errorf("%s\n live=%#v\nlocal=%#v", expected[i]["case"], expected[i], actual[i])
				}
			}
		})
	}
}

// A create that commits but loses its response must not leave the group behind.
func TestCommittedCreateWithLostResponseIsCleanedUp(t *testing.T) {
	for _, test := range []struct {
		name  string
		post  int32
		empty bool
	}{{"parent", 1, false}, {"child", 3, false}, {"parent without ID", 1, true}, {"child without ID", 3, true}} {
		t.Run(test.name, func(t *testing.T) {
			handler, err := server.HandlerForOrganization("example.test")
			if err != nil {
				t.Fatal(err)
			}
			var posts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && r.URL.Path == "/admin/directory/v1/groups" && posts.Add(1) == test.post {
					recorder := httptest.NewRecorder()
					handler.ServeHTTP(recorder, r)
					if recorder.Code != http.StatusOK {
						t.Errorf("forwarded create returned %d", recorder.Code)
					}
					if test.empty {
						// A 2xx that carries no group ID.
						w.Header().Set("Content-Type", "application/json")
						_, _ = w.Write([]byte("{}"))
						return
					}
					http.Error(w, "response lost", http.StatusBadGateway)
					return
				}
				handler.ServeHTTP(w, r)
			}))
			defer srv.Close()
			err = run("local", srv.URL, filepath.Join(t.TempDir(), "out.jsonl"))
			if err == nil || !strings.Contains(err.Error(), "outcome unknown") {
				t.Fatalf("run error = %v, want ambiguous create failure", err)
			}
			response, err := http.Get(srv.URL + "/admin/directory/v1/groups?customer=my_customer")
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			if response.StatusCode != http.StatusOK {
				t.Fatalf("list groups returned HTTP %d", response.StatusCode)
			}
			var groups directory.Groups
			if err := json.NewDecoder(response.Body).Decode(&groups); err != nil {
				t.Fatal(err)
			}
			for _, group := range groups.Groups {
				if strings.HasPrefix(group.Email, "floci-gcp-parity-") {
					t.Errorf("probe left %s behind: %v", group.Email, err)
				}
			}
		})
	}
}
