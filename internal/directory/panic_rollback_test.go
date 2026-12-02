package directory

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestPersistedPanicRollsBackResourceAuditAndNotice(t *testing.T) {
	path := filepath.Join(t.TempDir(), "workspace.db")
	store, err := OpenForDomain("example.test", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	before, err := store.encodeState()
	if err != nil {
		t.Fatal(err)
	}
	insert := func(email string) *http.Request {
		return httptest.NewRequest(http.MethodPost, "/admin/directory/v1/groups",
			strings.NewReader(`{"email":"`+email+`","name":"Probe"}`))
	}
	const interrupted = "interrupted mutation"
	panicking := store.PersistedHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		store.ServeHTTP(w, r)
		store.mu.Lock()
		store.pending = append(store.pending, pendingNotice{ChannelID: "test", Number: 1})
		store.mu.Unlock()
		panic(interrupted)
	}))
	func() {
		defer func() {
			if failure := recover(); failure != interrupted {
				t.Fatalf("got panic %v, want %q", failure, interrupted)
			}
		}()
		panicking.ServeHTTP(httptest.NewRecorder(), insert("discarded@example.test"))
	}()
	after, err := store.encodeState()
	if err != nil || !bytes.Equal(before, after) || len(store.pending) != 0 {
		t.Fatalf("panic changed state, activity or pending notices: %v", err)
	}
	w := httptest.NewRecorder()
	store.PersistedHTTP(store).ServeHTTP(w, insert("saved@example.test"))
	if w.Code != http.StatusOK {
		t.Fatalf("subsequent insert failed: %d %s", w.Code, w.Body)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenForDomain("example.test", path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if len(reopened.groups) != 1 || len(reopened.activities) != 1 || reopened.emails["saved@example.test"].id == "" {
		t.Fatal("restart did not preserve exactly the successful mutation")
	}
	var queued int
	if err := reopened.db.QueryRow("SELECT count(*) FROM outbox").Scan(&queued); err != nil || queued != 0 {
		t.Fatalf("durable outbox has %d notices: %v", queued, err)
	}
}
