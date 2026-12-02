package directory

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

func TestDWDRequestGuardSharesMutationAndGrantLock(t *testing.T) {
	for _, mode := range []string{"memory", "sqlite"} {
		t.Run(mode, func(t *testing.T) {
			store := New()
			if mode == "sqlite" {
				var err error
				store, err = OpenForDomain("example.test", filepath.Join(t.TempDir(), "workspace.db"))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := store.Close(); err != nil {
						t.Error(err)
					}
				})
			}
			held := func() {
				t.Helper()
				if store.requestMu.TryLock() {
					store.requestMu.Unlock()
					t.Fatal("operation ran outside the Workspace request lock")
				}
			}
			var executed bool
			handler := store.GuardedHTTP(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				held()
				executed = true
				w.WriteHeader(http.StatusNoContent)
			}), func(w http.ResponseWriter, r *http.Request) bool {
				held()
				if r.Method == http.MethodDelete {
					w.WriteHeader(http.StatusForbidden)
					return false
				}
				return true
			})
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/resource", nil))
			if w.Code != http.StatusForbidden || executed {
				t.Fatal("denied operation entered the mutation path")
			}
			w = httptest.NewRecorder()
			handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/resource", nil))
			if w.Code != http.StatusNoContent || !executed {
				t.Fatal("authorized operation did not run")
			}
			store.SerializedHTTP(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				held()
				w.WriteHeader(http.StatusNoContent)
			})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodDelete, "/grant", nil))
		})
	}
}

func TestDWDMigrationPreservesExistingOIDCState(t *testing.T) {
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "workspace.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := migrate(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO oidc_state VALUES ('http://workspace.test', 'signing-key', 'existing');
		DROP TABLE dwd_grants;
		PRAGMA user_version=4`); err != nil {
		t.Fatal(err)
	}
	if err := migrate(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	var key string
	if err := db.QueryRow("SELECT payload FROM oidc_state").Scan(&key); err != nil || key != "existing" {
		t.Fatalf("OIDC key changed across DWD migration: %q (%v)", key, err)
	}
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM dwd_grants").Scan(&count); err != nil || count != 0 {
		t.Fatalf("new grant table: count=%d (%v)", count, err)
	}
}
