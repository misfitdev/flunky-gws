package directory

import (
	"context"
	"encoding/json"
	"path/filepath"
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
	store.mu.Lock()
	err = store.restoreLocked(legacy, false)
	store.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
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
	defer reopened.Close()
	after, err := reopened.encodeState()
	if err == nil {
		err = reopened.commitState(context.Background(), after)
	}
	if err != nil {
		t.Fatalf("write after opening legacy database: %v", err)
	}
}
