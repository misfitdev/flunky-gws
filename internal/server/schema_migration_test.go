package server_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	directory "google.golang.org/api/admin/directory/v1"
	reports "google.golang.org/api/admin/reports/v1"
	"google.golang.org/api/option"
)

func TestPersistentSchemaTwoMigrationPreservesRecordsAndPendingPayload(t *testing.T) {
	srv, closeSource := openPersistentTestServer(t, filepath.Join(t.TempDir(), "source.db"), "example.test")
	opts := []option.ClientOption{option.WithEndpoint(srv.URL + "/"), option.WithoutAuthentication()}
	dir, _ := directory.NewService(context.Background(), opts...)
	group, err := dir.Groups.Insert(&directory.Group{Email: "migrated@example.test", Name: "Migrated"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	callback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	defer callback.Close()
	rep, _ := reports.NewService(context.Background(), opts...)
	if _, err := rep.Activities.Watch("all", "admin", &reports.Channel{Id: "migration-watch", Address: callback.URL, Type: "web_hook", Payload: true}).Do(); err != nil {
		t.Fatal(err)
	}
	response, err := http.Get(srv.URL + "/_floci/state")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	closeSource()
	var fixture struct {
		Watches map[string]struct {
			Generation string `json:"generation"`
		} `json:"watches"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	generation := fixture.Watches["migration-watch"].Generation
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, statement := range []string{
		`CREATE TABLE state (organization TEXT PRIMARY KEY,payload TEXT NOT NULL)`,
		`CREATE TABLE outbox (id INTEGER PRIMARY KEY AUTOINCREMENT,organization TEXT NOT NULL REFERENCES state(organization),channel_id TEXT NOT NULL,state TEXT NOT NULL,number INTEGER NOT NULL,generation TEXT NOT NULL DEFAULT '',payload TEXT,attempts INTEGER NOT NULL DEFAULT 0,next_attempt_at INTEGER NOT NULL DEFAULT 0)`,
		`CREATE INDEX outbox_organization ON outbox(organization,id)`,
		`CREATE INDEX outbox_due ON outbox(organization,next_attempt_at,id)`,
		`PRAGMA user_version=2`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO state VALUES (?,?)`, "example.test", string(raw)); err != nil {
		t.Fatal(err)
	}
	payload := `{"kind":"admin#reports#activity","events":[{"name":"CREATE_GROUP"}]}`
	due := time.Now().Add(time.Hour).UnixMilli()
	if _, err := db.Exec(`INSERT INTO outbox (id,organization,channel_id,state,number,generation,payload,attempts,next_attempt_at) VALUES (7,'example.test','migration-watch','CREATE_GROUP',3,?,?,4,?)`, generation, payload, due); err != nil {
		t.Fatal(err)
	}
	migrated, closeMigrated := openPersistentTestServer(t, path, "example.test")
	defer closeMigrated()
	dir, _ = directory.NewService(context.Background(), option.WithEndpoint(migrated.URL+"/"), option.WithoutAuthentication())
	got, err := dir.Groups.Get(group.Id).Do()
	if err != nil || got.Email != group.Email {
		t.Fatalf("readback: %#v %v", got, err)
	}
	var storedPayload, storedGeneration string
	var attempts int
	var storedDue int64
	if err := db.QueryRow(`SELECT payload,generation,attempts,next_attempt_at FROM outbox WHERE id=7`).Scan(&storedPayload, &storedGeneration, &attempts, &storedDue); err != nil {
		t.Fatal(err)
	}
	if storedPayload != payload || storedGeneration != generation || attempts != 4 || storedDue != due {
		t.Fatalf("lost outbox data: %s %s %d %d", storedPayload, storedGeneration, attempts, storedDue)
	}
	var legacy int
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name='state'`).Scan(&legacy); err != nil || legacy != 0 {
		t.Fatalf("legacy snapshot retained: %d %v", legacy, err)
	}
	// Relationship constraints apply independently of application validation.
	if _, err := db.Exec(`PRAGMA foreign_keys=ON`); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`INSERT INTO identity_addresses VALUES ('example.test','orphan@example.test','group','missing')`,
		`INSERT INTO resource_relations VALUES ('example.test','group','missing','membership','group','missing',NULL)`,
	} {
		if _, err := db.Exec(statement); err == nil {
			t.Fatalf("orphan accepted: %s", statement)
		}
	}
}
