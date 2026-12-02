package server_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/misfitdev/floci-gws/internal/server"
	directory "google.golang.org/api/admin/directory/v1"
	reports "google.golang.org/api/admin/reports/v1"
	"google.golang.org/api/option"
)

type capturedNotice struct {
	header  http.Header
	body    []byte
	readErr error
}

func takeNotice(t *testing.T, notices <-chan capturedNotice, state string) capturedNotice {
	t.Helper()
	select {
	case notice := <-notices:
		if notice.header.Get("X-Goog-Resource-State") != state {
			t.Fatalf("state=%s want %s", notice.header.Get("X-Goog-Resource-State"), state)
		}
		return notice
	case <-time.After(3 * time.Second):
		t.Fatalf("missing %s notice", state)
		return capturedNotice{}
	}
}

func TestOfficialWatchEventPayloads(t *testing.T) {
	for _, mode := range []string{"memory", "sqlite"} {
		t.Run(mode, func(t *testing.T) {
			var srv *httptest.Server
			if mode == "memory" {
				srv = httptest.NewServer(server.Handler())
				defer srv.Close()
			} else {
				var closeServer func()
				srv, closeServer = openPersistentTestServer(t, filepath.Join(t.TempDir(), "state.db"), "example.test")
				defer closeServer()
			}
			notices := make(chan capturedNotice, 8)
			callback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				captured := capturedNotice{header: r.Header.Clone(), body: body}
				if r.Header.Get("X-Goog-Resource-State") == "CREATE_GROUP" {
					client := &http.Client{Timeout: 500 * time.Millisecond}
					resp, err := client.Get(srv.URL + "/admin/directory/v1/groups/readable@example.test")
					captured.readErr = err
					if err == nil {
						resp.Body.Close()
						if resp.StatusCode != 200 {
							t.Errorf("callback read status=%d", resp.StatusCode)
						}
					}
				}
				notices <- captured
				w.WriteHeader(204)
			}))
			defer callback.Close()
			opts := []option.ClientOption{option.WithEndpoint(srv.URL + "/"), option.WithoutAuthentication()}
			dir, err := directory.NewService(context.Background(), opts...)
			if err != nil {
				t.Fatal(err)
			}
			rep, err := reports.NewService(context.Background(), opts...)
			if err != nil {
				t.Fatal(err)
			}
			watch, err := rep.Activities.Watch("all", "admin", &reports.Channel{Id: "payload-reports", Address: callback.URL, Type: "web_hook", Payload: true, Token: "fixture-token"}).EventName("CREATE_GROUP").Do()
			if err != nil {
				t.Fatal(err)
			}
			sync := takeNotice(t, notices, "sync")
			if len(sync.body) != 0 {
				t.Fatalf("sync body=%s", sync.body)
			}
			if _, err := dir.Groups.Insert(&directory.Group{Email: "readable@example.test", Name: "Readable"}).Do(); err != nil {
				t.Fatal(err)
			}
			event := takeNotice(t, notices, "CREATE_GROUP")
			if event.readErr != nil {
				t.Fatalf("callback could not read committed API state: %v", event.readErr)
			}
			var activity reports.Activity
			if err := json.Unmarshal(event.body, &activity); err != nil || activity.Kind != "admin#reports#activity" || len(activity.Events) != 1 || activity.Events[0].Name != "CREATE_GROUP" {
				t.Fatalf("activity payload=%s err=%v", event.body, err)
			}
			if event.header.Get("User-Agent") != "APIs-Google" || event.header.Get("X-Goog-Channel-Expiration") == "" || strings.Contains(watch.ResourceUri, "/watch") || !strings.HasPrefix(watch.ResourceUri, srv.URL+"/") {
				t.Fatalf("notification metadata: %#v watch=%#v", event.header, watch)
			}
			if _, err := dir.Users.Watch(&directory.Channel{Id: "payload-users", Address: callback.URL, Type: "web_hook", Payload: true}).Event("add").Domain("example.test").Do(); err != nil {
				t.Fatal(err)
			}
			takeNotice(t, notices, "sync")
			user, err := dir.Users.Insert(&directory.User{Password: "test-only-password", PrimaryEmail: "payload@example.test", Name: &directory.UserName{GivenName: "Payload", FamilyName: "User"}}).Do()
			if err != nil {
				t.Fatal(err)
			}
			event = takeNotice(t, notices, "add")
			var payload directory.User
			if err := json.Unmarshal(event.body, &payload); err != nil || payload.Id != user.Id || payload.PrimaryEmail != user.PrimaryEmail || payload.Kind != "admin#directory#user" || payload.Etag == user.Etag {
				t.Fatalf("user payload=%s err=%v", event.body, err)
			}
			guest, err := dir.Users.CreateGuest(&directory.DirectoryUsersCreateGuestRequest{
				Customer: "C-example.test", PrimaryGuestEmail: "guest@outside.test",
			}).Do()
			if err != nil {
				t.Fatal(err)
			}
			event = takeNotice(t, notices, "add")
			if err := json.Unmarshal(event.body, &payload); err != nil || payload.Id != guest.Id || payload.PrimaryEmail != guest.PrimaryEmail {
				t.Fatalf("guest payload=%s err=%v", event.body, err)
			}
		})
	}
}

func TestOfficialMemoryWatchCloseCancelsDelivery(t *testing.T) {
	handler, closeStore, err := server.Open(t.Context(), "example.test", "", server.OIDCConfig{})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(handler)
	defer srv.Close()
	started, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	callback := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-r.Context().Done():
			close(canceled)
		case <-release:
		}
	}))
	defer callback.Close()
	defer close(release)
	defer closeStore()
	api, err := directory.NewService(t.Context(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []directory.Channel{
		{Id: " leading", Type: "web_hook", Address: callback.URL},
		{Id: "valid", Type: "web_hook", Address: callback.URL, Token: "trailing\t"},
	} {
		_, err := api.Users.Watch(&invalid).Do()
		wantErrorCode(t, err, http.StatusBadRequest)
	}
	channel := &directory.Channel{Id: "valid", Type: "web_hook", Address: callback.URL}
	if _, err := api.Users.Watch(channel).Do(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("no callback started")
	}
	if err := closeStore(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("closing the store did not cancel its callback")
	}
	_, err = api.Users.Watch(channel).Do()
	wantErrorCode(t, err, http.StatusServiceUnavailable)
}

func TestPersistentOutboxChannelIsolationAndReuse(t *testing.T) {
	srv, closeServer := openPersistentTestServer(t, filepath.Join(t.TempDir(), "state.db"), "example.test")
	defer closeServer()
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) }))
	defer bad.Close()
	notices := make(chan capturedNotice, 16)
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		notices <- capturedNotice{header: r.Header.Clone()}
		w.WriteHeader(204)
	}))
	defer good.Close()
	opts := []option.ClientOption{option.WithEndpoint(srv.URL + "/"), option.WithoutAuthentication()}
	dir, _ := directory.NewService(context.Background(), opts...)
	rep, _ := reports.NewService(context.Background(), opts...)
	old, err := rep.Activities.Watch("all", "admin", &reports.Channel{Id: "reused", Address: bad.URL, Type: "web_hook"}).EventName("CREATE_GROUP").Do()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dir.Groups.Insert(&directory.Group{Email: "old@example.test", Name: "Old"}).Do(); err != nil {
		t.Fatal(err)
	}
	if _, err := rep.Activities.Watch("all", "admin", &reports.Channel{Id: "healthy", Address: good.URL, Type: "web_hook"}).EventName("CREATE_GROUP").Do(); err != nil {
		t.Fatal(err)
	}
	takeNotice(t, notices, "sync") // A retrying channel must not block this one.
	if err := rep.Channels.Stop(old).Do(); err != nil {
		t.Fatal(err)
	}
	if _, err := rep.Activities.Watch("all", "admin", &reports.Channel{Id: "reused", Address: good.URL, Type: "web_hook"}).EventName("CREATE_GROUP").Do(); err != nil {
		t.Fatal(err)
	}
	takeNotice(t, notices, "sync")
	select {
	case n := <-notices:
		t.Fatalf("stale notice reached replacement channel: %#v", n.header)
	case <-time.After(250 * time.Millisecond):
	}
	if _, err := dir.Groups.Insert(&directory.Group{Email: "new@example.test", Name: "New"}).Do(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		takeNotice(t, notices, "CREATE_GROUP")
	}
}

func TestPersistentCorruptOutboxRowsDoNotBlockDelivery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	srv, closeServer := openPersistentTestServer(t, path, "example.test")
	defer closeServer()
	notices := make(chan capturedNotice, 8)
	callback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		notices <- capturedNotice{header: r.Header.Clone()}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer callback.Close()
	opts := []option.ClientOption{option.WithEndpoint(srv.URL + "/"), option.WithoutAuthentication()}
	rep, err := reports.NewService(t.Context(), opts...)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := directory.NewService(t.Context(), opts...)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"corrupt-queue", "healthy-queue"} {
		_, err := rep.Activities.Watch("all", "admin", &reports.Channel{
			Id: id, Type: "web_hook", Address: callback.URL, Payload: true,
		}).EventName("CREATE_GROUP").Do()
		if err != nil {
			t.Fatal(err)
		}
		takeNotice(t, notices, "sync")
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("PRAGMA busy_timeout=1000"); err != nil {
		t.Fatal(err)
	}
	// Insert both unreadable rows ahead of the next real API mutation. The
	// worker must discard them without disabling either delivery channel.
	if _, err := db.Exec(`INSERT INTO outbox (organization,channel_id,state,number,generation,payload)
		SELECT organization,id,'corrupt-payload',2,json_extract(payload,'$.generation'),'{'
		  FROM workspace_resources WHERE kind='watch' AND id='corrupt-queue'
		UNION ALL
		SELECT organization,id,'corrupt-number','invalid',json_extract(payload,'$.generation'),'{}'
		  FROM workspace_resources WHERE kind='watch' AND id='corrupt-queue'`); err != nil {
		t.Fatal(err)
	}
	if _, err := dir.Groups.Insert(&directory.Group{Email: "new@example.test", Name: "New"}).Do(); err != nil {
		t.Fatal(err)
	}
	delivered := make(map[string]bool)
	for range 2 {
		header := takeNotice(t, notices, "CREATE_GROUP").header
		delivered[header.Get("X-Goog-Channel-ID")] = true
	}
	if !delivered["corrupt-queue"] || !delivered["healthy-queue"] {
		t.Fatalf("delivery only reached %v", delivered)
	}
	var invalid int
	if err := db.QueryRow("SELECT count(*) FROM outbox WHERE state LIKE 'corrupt-%'").Scan(&invalid); err != nil || invalid != 0 {
		t.Fatalf("invalid rows remaining: %d (%v)", invalid, err)
	}
}

func TestPersistentPermanentCallbackFailureIsNotRetried(t *testing.T) {
	srv, closeServer := openPersistentTestServer(t, filepath.Join(t.TempDir(), "state.db"), "example.test")
	defer closeServer()
	var attempts atomic.Int64
	callback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { attempts.Add(1); w.WriteHeader(400) }))
	defer callback.Close()
	rep, _ := reports.NewService(context.Background(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if _, err := rep.Activities.Watch("all", "admin", &reports.Channel{Id: "permanent", Address: callback.URL, Type: "web_hook"}).Do(); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(time.Second)
	for attempts.Load() == 0 {
		select {
		case <-deadline:
			t.Fatal("callback was not attempted")
		case <-time.After(10 * time.Millisecond):
		}
	}
	time.Sleep(500 * time.Millisecond)
	if attempts.Load() != 1 {
		t.Fatalf("permanent failure retried %d times", attempts.Load())
	}
}

func TestPersistentExclusiveOpenAndSchemaOneMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	_, closeStore, err := server.HandlerForOrganizationSQLite("example.test", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := server.HandlerForOrganizationSQLite("example.test", path); err == nil {
		t.Fatal("second emulator opened the same state file")
	}
	if err := closeStore(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := server.HandlerForOrganizationSQLite("other.test", path); err == nil {
		t.Fatal("empty database was not organization-bound")
	}
	legacy := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", legacy)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"CREATE TABLE state (organization TEXT PRIMARY KEY,payload TEXT NOT NULL)",
		"CREATE TABLE outbox (id INTEGER PRIMARY KEY AUTOINCREMENT,organization TEXT NOT NULL,channel_id TEXT NOT NULL,state TEXT NOT NULL,number INTEGER NOT NULL)",
		"INSERT INTO state VALUES ('example.test','{\"version\":1,\"organization\":\"example.test\",\"primary\":\"example.test\"}')",
		"INSERT INTO outbox (organization,channel_id,state,number) VALUES ('example.test','old','exists',2)",
		"PRAGMA user_version=1",
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := server.HandlerForOrganizationSQLite("example.test", legacy); err == nil {
		t.Fatal("unrecoverable legacy event payload silently migrated")
	}
	if _, err := db.Exec("DELETE FROM outbox"); err != nil {
		t.Fatal(err)
	}
	_, closeLegacy, err := server.HandlerForOrganizationSQLite("example.test", legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := closeLegacy(); err != nil {
		t.Fatal(err)
	}
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 5 {
		t.Fatalf("version=%d err=%v", version, err)
	}
	db.Close()
}

func TestPersistentOutboxInsertFailureRollsBackResourceAndAudit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	srv, closeServer := openPersistentTestServer(t, path, "example.test")
	defer closeServer()
	callback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }))
	defer callback.Close()
	opts := []option.ClientOption{option.WithEndpoint(srv.URL + "/"), option.WithoutAuthentication()}
	dir, _ := directory.NewService(context.Background(), opts...)
	rep, _ := reports.NewService(context.Background(), opts...)
	if _, err := rep.Activities.Watch("all", "admin", &reports.Channel{Id: "outbox-failure", Address: callback.URL, Type: "web_hook", Payload: true}).Do(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE TRIGGER reject_notice BEFORE INSERT ON outbox WHEN NEW.state='CREATE_GROUP' BEGIN SELECT RAISE(ABORT,'outbox write blocked'); END"); err != nil {
		t.Fatal(err)
	}
	_, err = dir.Groups.Insert(&directory.Group{Email: "must-rollback@example.test", Name: "Rollback"}).Do()
	wantErrorCode(t, err, 500)
	groups, err := dir.Groups.List().Customer("my_customer").Do()
	if err != nil || len(groups.Groups) != 0 {
		t.Fatalf("resource survived failed outbox write: %#v %v", groups, err)
	}
	activities, err := rep.Activities.List("all", "admin").Do()
	if err != nil || len(activities.Items) != 0 {
		t.Fatalf("activity survived failed outbox write: %#v %v", activities, err)
	}
	var resources int
	if err := db.QueryRow("SELECT count(*) FROM workspace_resources WHERE kind='group'").Scan(&resources); err != nil || resources != 0 {
		t.Fatalf("database mutation survived rollback: %v", err)
	}
	if _, err := db.Exec("DROP TRIGGER reject_notice"); err != nil {
		t.Fatal(err)
	}
	group, err := dir.Groups.Insert(&directory.Group{Email: "must-rollback@example.test", Name: "Rollback"}).Do()
	if err != nil {
		t.Fatalf("retry after failed outbox write: %v", err)
	}
	if err := db.QueryRow("SELECT count(*) FROM workspace_resources WHERE kind='group' AND id=?", group.Id).Scan(&resources); err != nil || resources != 1 {
		t.Fatalf("retry was not durable: rows=%d err=%v", resources, err)
	}
}

func TestOfficialMemoryWatchSurvivesFailedWritesDuringDelivery(t *testing.T) {
	handler, closeStore, err := server.Open(t.Context(), "example.test", "", server.OIDCConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore()
	srv := httptest.NewServer(handler)
	defer srv.Close()
	var mu sync.Mutex
	var states []string
	var attempts atomic.Int32
	failedFirst := make(chan struct{})
	callback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Fail the first sync attempt so the worker retries, re-reading its
		// registration without a queue receive, while writes roll back.
		if attempts.Add(1) == 1 {
			close(failedFirst)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		mu.Lock()
		states = append(states, r.Header.Get("X-Goog-Resource-State"))
		mu.Unlock()
	}))
	defer callback.Close()
	api, err := directory.NewService(t.Context(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := api.Users.Watch(&directory.Channel{Id: "busy", Type: "web_hook", Address: callback.URL}).Do(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-failedFirst:
	case <-time.After(3 * time.Second):
		t.Fatal("no sync notice delivered")
	}
	// Each rejected insert rolls state back while the worker waits to retry.
	for i := range 20 {
		_, err := api.Users.Insert(&directory.User{PrimaryEmail: fmt.Sprintf("bad%d@example.test", i)}).Do()
		wantErrorCode(t, err, http.StatusBadRequest)
	}
	if _, err := api.Users.Insert(&directory.User{
		PrimaryEmail: "kept@example.test", Password: "test-only-password",
		Name: &directory.UserName{GivenName: "Kept", FamilyName: "User"},
	}).Do(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		mu.Lock()
		got := slices.Clone(states)
		mu.Unlock()
		if slices.Equal(got, []string{"sync", "add"}) {
			return
		}
		if len(got) > 2 || time.Now().After(deadline) {
			t.Fatalf("delivered states = %v, want [sync add]", got)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
