package server_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/misfitdev/floci-gws/internal/server"
	datatransfer "google.golang.org/api/admin/datatransfer/v1"
	directory "google.golang.org/api/admin/directory/v1"
	reports "google.golang.org/api/admin/reports/v1"
	"google.golang.org/api/cloudidentity/v1"
	groupssettings "google.golang.org/api/groupssettings/v1"
	"google.golang.org/api/option"
	"google.golang.org/api/sheets/v4"
	_ "modernc.org/sqlite"
)

func TestSQLiteOpenHonorsCanceledStartup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "canceled.db")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, closeStore, err := server.Open(ctx, "example.test", path, server.OIDCConfig{})
	if closeStore != nil {
		t.Cleanup(func() { _ = closeStore() })
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("opening with canceled context: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("canceled startup touched database: %v", err)
	}
}

func TestSQLiteOpenDeadlineWhileDatabaseIsBusy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "busy.db")
	_, closeStore, err := server.Open(t.Context(), "example.test", path, server.OIDCConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if err := closeStore(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	writer, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if _, err := writer.ExecContext(t.Context(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer writer.ExecContext(t.Context(), "ROLLBACK")

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, closeStore, err = server.Open(ctx, "example.test", path, server.OIDCConfig{})
	if closeStore != nil {
		_ = closeStore()
	}
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) >= 2*time.Second {
		t.Fatalf("busy startup exceeded its budget: %v after %v", err, time.Since(start))
	}
}

func openPersistentTestServer(t *testing.T, path, domain string) (*httptest.Server, func()) {
	t.Helper()
	handler, closeStore, err := server.HandlerForOrganizationSQLite(domain, path)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(handler)
	return srv, func() {
		srv.Close()
		if err := closeStore(); err != nil {
			t.Error(err)
		}
	}
}

func TestPersistentOfficialClientRestartAndFixtures(t *testing.T) {
	path := filepath.Join(t.TempDir(), "workspace.db")
	srv, closeServer := openPersistentTestServer(t, path, "example.test")
	options := []option.ClientOption{option.WithEndpoint(srv.URL + "/"), option.WithoutAuthentication()}
	dir, err := directory.NewService(context.Background(), options...)
	if err != nil {
		t.Fatal(err)
	}
	group, err := dir.Groups.Insert(&directory.Group{Email: "durable@example.test", Name: "Durable"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	user, err := dir.Users.Insert(&directory.User{Password: "test-only-password", PrimaryEmail: "person@example.test", Name: &directory.UserName{GivenName: "Persistent", FamilyName: "Person"}}).Do()
	if err != nil {
		t.Fatal(err)
	}
	newOwner, err := dir.Users.Insert(&directory.User{Password: "test-only-password", PrimaryEmail: "next@example.test", Name: &directory.UserName{GivenName: "Next", FamilyName: "Owner"}}).Do()
	if err != nil {
		t.Fatal(err)
	}
	drive := fixtureRequest(t, http.MethodPost, srv.URL+"/_floci/fixtures/drive/files", map[string]any{"ownerUserId": user.Id, "shared": false})
	calendar := fixtureRequest(t, http.MethodPost, srv.URL+"/_floci/fixtures/calendar/events", map[string]any{"ownerUserId": user.Id, "startTime": time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339), "private": false, "primaryCalendar": true, "hasGuestOrResource": true, "hasResource": true})
	transfers, err := datatransfer.NewService(context.Background(), options...)
	if err != nil {
		t.Fatal(err)
	}
	transfer, err := transfers.Transfers.Insert(&datatransfer.DataTransfer{OldOwnerUserId: user.Id, NewOwnerUserId: newOwner.Id, ApplicationDataTransfers: []*datatransfer.ApplicationDataTransfer{
		{ApplicationId: 55656082996, ApplicationTransferParams: []*datatransfer.ApplicationTransferParam{{Key: "PRIVACY_LEVEL", Value: []string{"PRIVATE", "SHARED"}}}},
		{ApplicationId: 435070579839, ApplicationTransferParams: []*datatransfer.ApplicationTransferParam{{Key: "RELEASE_RESOURCES", Value: []string{"TRUE"}}}},
	}}).Do()
	if err != nil || transfer.OverallTransferStatusCode != "COMPLETED" {
		t.Fatalf("transfer: %#v, %v", transfer, err)
	}
	settings, err := groupssettings.NewService(context.Background(), option.WithEndpoint(srv.URL+"/groups/v1/groups/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := settings.Groups.Patch(group.Email, &groupssettings.Groups{EnableCollaborativeInbox: "true"}).Do(); err != nil {
		t.Fatal(err)
	}
	identity, err := cloudidentity.NewService(context.Background(), options...)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := identity.Groups.Patch("groups/"+group.Id, &cloudidentity.Group{Labels: map[string]string{"cloudidentity.googleapis.com/groups.discussion_forum": "", "cloudidentity.googleapis.com/groups.security": ""}}).UpdateMask("labels").Do(); err != nil {
		t.Fatal(err)
	}
	sheetAPI, err := sheets.NewService(context.Background(), options...)
	if err != nil {
		t.Fatal(err)
	}
	created, err := sheetAPI.Spreadsheets.Create(&sheets.Spreadsheet{Properties: &sheets.SpreadsheetProperties{Title: "Durable chart"}}).Do()
	if err != nil {
		t.Fatal(err)
	}
	_, err = sheetAPI.Spreadsheets.Values.Update(created.SpreadsheetId, "Sheet1!A1:B1", &sheets.ValueRange{Values: [][]interface{}{{"Name", "Manager"}}}).ValueInputOption("RAW").Do()
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.Get(srv.URL + "/_floci/state")
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil || response.StatusCode != 200 {
		t.Fatalf("export: %s, %v", response.Status, err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(fixture, &decoded); err != nil || decoded["organization"] != "example.test" {
		t.Fatalf("fixture: %v, %v", decoded, err)
	}
	closeServer()
	srv, closeServer = openPersistentTestServer(t, path, "example.test")
	defer closeServer()
	options = []option.ClientOption{option.WithEndpoint(srv.URL + "/"), option.WithoutAuthentication()}
	dir, _ = directory.NewService(context.Background(), options...)
	readback, err := dir.Groups.Get(group.Id).Do()
	if err != nil || readback.Email != group.Email {
		t.Fatalf("group restart: %#v, %v", readback, err)
	}
	readUser, err := dir.Users.Get(user.Id).Do()
	if err != nil || readUser.PrimaryEmail != user.PrimaryEmail {
		t.Fatalf("user restart: %#v, %v", readUser, err)
	}
	transfers, _ = datatransfer.NewService(context.Background(), options...)
	readTransfer, err := transfers.Transfers.Get(transfer.Id).Do()
	if err != nil || readTransfer.OverallTransferStatusCode != "COMPLETED" {
		t.Fatalf("transfer restart: %#v, %v", readTransfer, err)
	}
	for _, item := range []struct {
		path string
		id   any
	}{{"drive/files", drive["id"]}, {"calendar/events", calendar["id"]}} {
		read := fixtureRequest(t, http.MethodGet, srv.URL+"/_floci/fixtures/"+item.path+"/"+item.id.(string), nil)
		if read["ownerUserId"] != newOwner.Id {
			t.Fatalf("ownership restart: %#v", read)
		}
	}
	settings, _ = groupssettings.NewService(context.Background(), option.WithEndpoint(srv.URL+"/groups/v1/groups/"), option.WithoutAuthentication())
	readSettings, err := settings.Groups.Get(group.Email).Do()
	if err != nil || readSettings.EnableCollaborativeInbox != "true" {
		t.Fatalf("settings restart: %#v, %v", readSettings, err)
	}
	identity, _ = cloudidentity.NewService(context.Background(), options...)
	readIdentity, err := identity.Groups.Get("groups/" + group.Id).Do()
	if err != nil || len(readIdentity.Labels) != 2 {
		t.Fatalf("labels restart: %#v, %v", readIdentity, err)
	}
	rep, err := reports.NewService(context.Background(), options...)
	if err != nil {
		t.Fatal(err)
	}
	activities, err := rep.Activities.List("all", "admin").Do()
	if err != nil || len(activities.Items) < 2 {
		t.Fatalf("audit restart: %#v, %v", activities, err)
	}
	sheetAPI, _ = sheets.NewService(context.Background(), options...)
	values, err := sheetAPI.Spreadsheets.Values.Get(created.SpreadsheetId, "Sheet1!A1:B1").Do()
	if err != nil || len(values.Values) != 1 || values.Values[0][1] != "Manager" {
		t.Fatalf("sheet restart: %#v, %v", values, err)
	}
	importRequest, _ := http.NewRequest(http.MethodPost, srv.URL+"/_floci/state", bytes.NewReader(fixture))
	importResponse, err := http.DefaultClient.Do(importRequest)
	if err != nil {
		t.Fatal(err)
	}
	importResponse.Body.Close()
	if importResponse.StatusCode != 409 {
		t.Fatalf("nonempty import: %s", importResponse.Status)
	}
	importRequest, _ = http.NewRequest(http.MethodPost, srv.URL+"/_floci/state?reset=true", bytes.NewReader(fixture))
	importResponse, err = http.DefaultClient.Do(importRequest)
	if err != nil {
		t.Fatal(err)
	}
	importResponse.Body.Close()
	if importResponse.StatusCode != 200 {
		t.Fatalf("reset import: %s", importResponse.Status)
	}
	if _, err := dir.Groups.Get(group.Id).Do(); err != nil {
		t.Fatalf("group after import: %v", err)
	}
	seedServer, closeSeed := openPersistentTestServer(t, filepath.Join(t.TempDir(), "seed.db"), "example.test")
	seedRequest, _ := http.NewRequest(http.MethodPost, seedServer.URL+"/_floci/state", bytes.NewReader(fixture))
	seedResponse, err := http.DefaultClient.Do(seedRequest)
	if err != nil {
		t.Fatal(err)
	}
	seedResponse.Body.Close()
	if seedResponse.StatusCode != 200 {
		t.Fatalf("empty seed: %s", seedResponse.Status)
	}
	seedDir, _ := directory.NewService(context.Background(), option.WithEndpoint(seedServer.URL+"/"), option.WithoutAuthentication())
	if seeded, err := seedDir.Groups.Get(group.Id).Do(); err != nil || seeded.Email != group.Email {
		t.Fatalf("seed readback: %#v, %v", seeded, err)
	}
	closeSeed()
	if _, _, err := server.HandlerForOrganizationSQLite("other.test", path); err == nil {
		t.Fatal("foreign organization opened database")
	}
}

func TestPersistentSchemaMigrationFromVersionZero(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE legacy_marker (value TEXT)"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	_, closeServer := openPersistentTestServer(t, path, "example.test")
	closeServer()
	db, err = sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 5 {
		t.Fatalf("migration version: %d, %v", version, err)
	}
	var marker string
	if err := db.QueryRow("SELECT name FROM sqlite_master WHERE name='legacy_marker'").Scan(&marker); err != nil {
		t.Fatalf("legacy data removed: %v", err)
	}
}

func TestPersistentFailedCommitRollsBackMutation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "workspace.db")
	srv, closeServer := openPersistentTestServer(t, path, "example.test")
	defer closeServer()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	dir, err := directory.NewService(context.Background(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	callback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }))
	defer callback.Close()
	rep, err := reports.NewService(context.Background(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rep.Activities.Watch("all", "admin", &reports.Channel{Id: "rollback-watch", Type: "web_hook", Address: callback.URL}).EventName("CREATE_GROUP").Do(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TRIGGER reject_state BEFORE INSERT ON workspace_resources WHEN NEW.kind='group' BEGIN SELECT RAISE(ABORT, 'write blocked'); END"); err != nil {
		t.Fatal(err)
	}
	if _, err := dir.Groups.Insert(&directory.Group{Email: "rollback@example.test", Name: "Rollback"}).Do(); err == nil {
		t.Fatal("mutation acknowledged despite failed commit")
	}
	if _, err := db.Exec("DROP TRIGGER reject_state"); err != nil {
		t.Fatal(err)
	}
	list, err := dir.Groups.List().Customer("my_customer").Do()
	if err != nil || len(list.Groups) != 0 {
		t.Fatalf("failed write leaked: %#v, %v", list, err)
	}
	activities, err := rep.Activities.List("all", "admin").Do()
	if err != nil || len(activities.Items) != 0 {
		t.Fatalf("failed write leaked audit: %#v, %v", activities, err)
	}
	var pendingExists int
	if err := db.QueryRow("SELECT count(*) FROM outbox WHERE state='CREATE_GROUP'").Scan(&pendingExists); err != nil || pendingExists != 0 {
		t.Fatalf("failed write leaked notice: %d, %v", pendingExists, err)
	}
	if _, err := dir.Groups.Insert(&directory.Group{Email: "rollback@example.test", Name: "Rollback"}).Do(); err != nil {
		t.Fatalf("rollback failed: %v", err)
	}
}

func TestPersistentNoticeReplaysAfterRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "workspace.db")
	var accepted atomic.Bool
	var delivered atomic.Int64
	callback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !accepted.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if r.Header.Get("X-Goog-Resource-State") == "CREATE_GROUP" {
			delivered.Add(1)
		}
	}))
	defer callback.Close()
	srv, closeServer := openPersistentTestServer(t, path, "example.test")
	dir, err := directory.NewService(context.Background(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	rep, err := reports.NewService(context.Background(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	_, err = rep.Activities.Watch("all", "admin", &reports.Channel{Id: "durable-watch", Type: "web_hook", Address: callback.URL}).EventName("CREATE_GROUP").Do()
	if err != nil {
		t.Fatal(err)
	}
	_, err = dir.Groups.Insert(&directory.Group{Email: "notice@example.test", Name: "Notice"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	closeServer()
	accepted.Store(true)
	srv, closeServer = openPersistentTestServer(t, path, "example.test")
	defer closeServer()
	deadline := time.After(5 * time.Second)
	for delivered.Load() == 0 {
		select {
		case <-deadline:
			t.Fatal("pending notice was not replayed")
		case <-time.After(50 * time.Millisecond):
		}
	}
	_ = srv
}

func TestPersistentDeletedUserDoesNotKeepOrganizationalUnitAlive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "units.db")
	srv, closeServer := openPersistentTestServer(t, path, "example.test")
	dir, _ := directory.NewService(context.Background(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	unit, err := dir.Orgunits.Insert("my_customer", &directory.OrgUnit{Name: "Temporary", ParentOrgUnitPath: "/"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	user, err := dir.Users.Insert(&directory.User{PrimaryEmail: "deleted-unit@example.test", Password: "test-only-password", Name: &directory.UserName{GivenName: "Deleted", FamilyName: "Unit"}, OrgUnitPath: unit.OrgUnitPath}).Do()
	if err != nil {
		t.Fatal(err)
	}
	if err := dir.Users.Delete(user.Id).Do(); err != nil {
		t.Fatal(err)
	}
	if err := dir.Orgunits.Delete("my_customer", unit.OrgUnitPath).Do(); err != nil {
		t.Fatalf("deleted user incorrectly retains unit: %v", err)
	}
	closeServer()
	srv, closeServer = openPersistentTestServer(t, path, "example.test")
	defer closeServer()
	dir, _ = directory.NewService(context.Background(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err := dir.Users.Undelete(user.Id, &directory.UserUndelete{OrgUnitPath: "/"}).Do(); err != nil {
		t.Fatal(err)
	}
	restored, err := dir.Users.Get(user.Id).Do()
	if err != nil || restored.OrgUnitPath != "/" {
		t.Fatalf("restored: %#v %v", restored, err)
	}
}

func TestPersistentFailedCommitDoesNotWedgeLaterWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "workspace.db")
	srv, closeServer := openPersistentTestServer(t, path, "example.test")
	defer func() { closeServer() }()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	dir, err := directory.NewService(t.Context(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	// The dangling edge violates a deferred foreign key, so the statement
	// succeeds and the failure surfaces at COMMIT.
	if _, err := db.Exec(`CREATE TRIGGER dangling_edge AFTER INSERT ON workspace_resources WHEN NEW.kind='group' BEGIN
		INSERT INTO resource_relations (organization,owner_kind,owner_id,relation,target_kind,target_id) VALUES (NEW.organization,'group',NEW.id,'membership','user','missing');
	END`); err != nil {
		t.Fatal(err)
	}
	_, err = dir.Groups.Insert(&directory.Group{Email: "rejected@example.test", Name: "Rejected"}).Do()
	wantErrorCode(t, err, http.StatusInternalServerError)
	if _, err := db.Exec("DROP TRIGGER dangling_edge"); err != nil {
		t.Fatal(err)
	}
	group, err := dir.Groups.Insert(&directory.Group{Email: "retried@example.test", Name: "Retried"}).Do()
	if err != nil {
		t.Fatalf("write after failed COMMIT: %v", err)
	}
	closeServer()
	srv, closeServer = openPersistentTestServer(t, path, "example.test")
	dir, err = directory.NewService(t.Context(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	list, err := dir.Groups.List().Customer("my_customer").Do()
	if err != nil || len(list.Groups) != 1 || list.Groups[0].Id != group.Id || list.Groups[0].Email != "retried@example.test" {
		t.Fatalf("durable groups after restart: %#v (%v)", list, err)
	}
}
