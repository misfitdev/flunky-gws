package directory

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Earlier releases persisted state that POST /_floci/state now rejects. Such
// a database must still open and accept writes.
func TestLegacyPersistedStateOpensButStrictImportRejects(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	store, err := OpenForDomain("example.test", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	raw, err := store.encodeState()
	if err != nil {
		t.Fatal(err)
	}
	var legacy stateSnapshot
	if err := json.Unmarshal(raw, &legacy); err != nil {
		t.Fatal(err)
	}
	legacy.Next = 100
	legacy.Users = map[string]*storedRecord{"1": {Data: object{"id": "1", "primaryEmail": "o@example.test"}, Domain: "example.test", Customer: "C-example.test"}}
	legacy.Emails = map[string]storedRef{"o@example.test": {Kind: "user", ID: "1"}}
	legacy.DriveFiles = map[string]object{"50": {"id": "50", "ownerUserId": "1"}}
	legacy.Watches = map[string]storedWatch{" padded ": {
		Channel: object{"id": " padded ", "address": "http://127.0.0.1:9/hook", "token": "tok "},
		Kind:    "users", Sequence: 1, Expires: time.Now().Add(time.Hour), Generation: "g",
	}}
	if err := validateSnapshot(legacy, "example.test", true); err == nil {
		t.Fatal("strict import accepted legacy state")
	}
	if err := validateSnapshot(legacy, "example.test", false); err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	store.restoreSnapshotLocked(legacy, false)
	store.mu.Unlock()
	encoded, err := store.encodeState()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.commitState(context.Background(), encoded); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenForDomain("example.test", path)
	if err != nil {
		t.Fatalf("legacy database did not open: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	if reopened.driveFiles["50"] == nil || reopened.watches[" padded "] == nil {
		t.Fatalf("legacy records dropped on open: drive=%v watch=%v", reopened.driveFiles["50"], reopened.watches[" padded "])
	}
	w := httptest.NewRecorder()
	reopened.PersistedHTTP(reopened).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/admin/directory/v1/groups",
		strings.NewReader(`{"email":"after@example.test","name":"After"}`)))
	if w.Code != http.StatusOK {
		t.Fatalf("write after opening legacy database: %d %s", w.Code, w.Body)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	final, err := OpenForDomain("example.test", path)
	if err != nil {
		t.Fatal(err)
	}
	defer final.Close()
	if final.emails["after@example.test"].id == "" || final.driveFiles["50"] == nil || final.watches[" padded "] == nil {
		t.Fatal("restart lost the new write or the legacy records")
	}
}
