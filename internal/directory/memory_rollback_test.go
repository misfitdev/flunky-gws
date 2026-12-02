package directory

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func memoryStoreWithWatch(t *testing.T) (*Directory, *watchRegistration) {
	t.Helper()
	store, err := NewForDomain("example.test")
	if err != nil {
		t.Fatal(err)
	}
	watch := &watchRegistration{
		channel: object{"id": "w"}, kind: "reports", application: "admin", userKey: "all",
		expires: time.Now().Add(time.Hour), generation: "g1", queue: make(chan notice, 4),
	}
	watch.active.Store(true)
	store.watches["w"] = watch
	return store, watch
}

func insertGroupRequest(email string) *http.Request {
	return httptest.NewRequest(http.MethodPost, "/admin/directory/v1/groups", strings.NewReader(`{"email":"`+email+`","name":"Probe"}`))
}

func TestMemoryFailedMutationRollsBackStateAndNotices(t *testing.T) {
	for _, mode := range []string{"panic", "error"} {
		t.Run(mode, func(t *testing.T) {
			store, watch := memoryStoreWithWatch(t)
			before, err := store.encodeState()
			if err != nil {
				t.Fatal(err)
			}
			const interrupted = "interrupted mutation"
			failing := store.PersistedHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				store.ServeHTTP(httptest.NewRecorder(), r)
				store.mu.Lock()
				store.queueNoticeLocked(watch, "exists")
				store.mu.Unlock()
				if mode == "panic" {
					panic(interrupted)
				}
				http.Error(w, "late failure", http.StatusInternalServerError)
			}))
			func() {
				defer func() {
					if failure := recover(); mode == "panic" && failure != interrupted {
						t.Fatalf("got panic %v, want %q", failure, interrupted)
					}
				}()
				failing.ServeHTTP(httptest.NewRecorder(), insertGroupRequest("discarded@example.test"))
			}()
			after, err := store.encodeState()
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("failed request changed state: %v", err)
			}
			if len(watch.queue) != 0 || len(store.pending) != 0 || store.inRequest {
				t.Fatalf("failed request leaked notices: queued=%d pending=%d inRequest=%v", len(watch.queue), len(store.pending), store.inRequest)
			}
			if store.watches["w"] != watch || !watch.active.Load() || watch.sequence != 0 {
				t.Fatalf("rollback replaced or advanced the live watch: same=%v active=%v sequence=%d", store.watches["w"] == watch, watch.active.Load(), watch.sequence)
			}

			ok := store.PersistedHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				store.ServeHTTP(w, r)
				store.mu.Lock()
				store.queueNoticeLocked(watch, "exists")
				store.mu.Unlock()
			}))
			w := httptest.NewRecorder()
			ok.ServeHTTP(w, insertGroupRequest("saved@example.test"))
			if w.Code != http.StatusOK || len(store.groups) != 1 || store.emails["saved@example.test"].id == "" {
				t.Fatalf("subsequent insert: %d %s", w.Code, w.Body)
			}
			// The watch matches the insert's CREATE_GROUP activity as well as
			// the explicitly queued notice.
			if len(watch.queue) != 2 || len(store.pending) != 0 {
				t.Fatalf("successful request notices: queued=%d pending=%d", len(watch.queue), len(store.pending))
			}
			for want := uint64(1); want <= 2; want++ {
				if got := <-watch.queue; got.number != want {
					t.Fatalf("delivered notice number %d, want %d", got.number, want)
				}
			}
		})
	}
}

func TestLockedReleasesStateMutexOnPanic(t *testing.T) {
	store := New()
	func() {
		defer func() { _ = recover() }()
		_, _, _ = store.locked(func() (any, int, error) { panic("handler panic") })
	}()
	if !store.mu.TryLock() {
		t.Fatal("state mutex still held after a handler panic")
	}
	store.mu.Unlock()
}

func TestMemoryRollbackOptOutKeepsStateButDropsFailedNotices(t *testing.T) {
	store, watch := memoryStoreWithWatch(t)
	store.DisableMemoryRollback()
	failing := store.PersistedHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		store.ServeHTTP(httptest.NewRecorder(), r)
		http.Error(w, "late failure", http.StatusInternalServerError)
	}))
	failing.ServeHTTP(httptest.NewRecorder(), insertGroupRequest("kept@example.test"))
	if len(store.groups) != 1 {
		t.Fatalf("opt-out restored state: %d groups", len(store.groups))
	}
	if len(watch.queue) != 0 || len(store.pending) != 0 || store.inRequest {
		t.Fatalf("failed request leaked notices: queued=%d pending=%d inRequest=%v", len(watch.queue), len(store.pending), store.inRequest)
	}
	w := httptest.NewRecorder()
	store.PersistedHTTP(store).ServeHTTP(w, insertGroupRequest("saved@example.test"))
	if w.Code != http.StatusOK || len(watch.queue) != 1 {
		t.Fatalf("successful request: %d, queued=%d", w.Code, len(watch.queue))
	}
}

func TestMemoryStateImportRebuildsMatchingWatch(t *testing.T) {
	store, watch := memoryStoreWithWatch(t)
	store.startMemoryWatchLocked(watch)
	raw, err := store.encodeState()
	if err != nil {
		t.Fatal(err)
	}
	var snapshot stateSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatal(err)
	}
	stored := snapshot.Watches["w"]
	stored.Channel = object{"id": "w", "address": "https://replacement.example/hook"}
	snapshot.Watches["w"] = stored
	store.mu.Lock()
	store.restoreSnapshotLocked(snapshot, false)
	replaced := store.watches["w"]
	store.mu.Unlock()
	t.Cleanup(func() { _ = store.Close() })
	if replaced == watch || watch.active.Load() {
		t.Fatal("state import reused the old watch registration")
	}
	if str(replaced.channel, "address") != "https://replacement.example/hook" {
		t.Fatalf("imported channel = %v", replaced.channel)
	}
}

func TestFailedStateImportDoesNotAdvanceImportGeneration(t *testing.T) {
	store, err := NewForDomain("example.test")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := store.encodeState()
	if err != nil {
		t.Fatal(err)
	}
	var snapshot stateSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatal(err)
	}
	importThen := func(status int) {
		store.PersistedHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := store.importState(r, snapshot); err != nil {
				t.Fatal(err)
			}
			w.WriteHeader(status)
		})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/_floci/state?reset=true", nil))
	}
	importThen(http.StatusInternalServerError)
	if store.importGeneration != 0 || store.importPending {
		t.Fatalf("failed import advanced generation to %d (pending %v)", store.importGeneration, store.importPending)
	}
	importThen(http.StatusOK)
	if store.importGeneration != 1 || store.importPending {
		t.Fatalf("committed import generation = %d (pending %v)", store.importGeneration, store.importPending)
	}
}

func TestFailedImportWithoutRollbackStillRetiresCredentials(t *testing.T) {
	store, err := NewForDomain("example.test")
	if err != nil {
		t.Fatal(err)
	}
	store.DisableMemoryRollback()
	raw, err := store.encodeState()
	if err != nil {
		t.Fatal(err)
	}
	var snapshot stateSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatal(err)
	}
	// Without a snapshot the import stays applied after the late failure.
	store.PersistedHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := store.importState(r, snapshot); err != nil {
			t.Fatal(err)
		}
		w.WriteHeader(http.StatusInternalServerError)
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/_floci/state?reset=true", nil))
	if store.importGeneration != 1 {
		t.Fatalf("import generation = %d, want 1", store.importGeneration)
	}
}
