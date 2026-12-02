package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/misfitdev/floci-gws/internal/server"
	directory "google.golang.org/api/admin/directory/v1"
	reports "google.golang.org/api/admin/reports/v1"
	"google.golang.org/api/option"
	"google.golang.org/api/sheets/v4"
)

func TestOfficialReportsImportedMemoryWatchDelivers(t *testing.T) {
	handler, err := server.HandlerForOrganization("example.test")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(handler)
	defer srv.Close()
	callback, notices := noticeServer(t)
	defer callback.Close()
	opts := []option.ClientOption{option.WithEndpoint(srv.URL + "/"), option.WithoutAuthentication()}
	rep, err := reports.NewService(context.Background(), opts...)
	if err != nil {
		t.Fatal(err)
	}
	channel, err := rep.Activities.Watch("all", "admin", &reports.Channel{Id: "imported-memory", Type: "web_hook", Address: callback.URL}).EventName("CREATE_GROUP").Do()
	if err != nil {
		t.Fatal(err)
	}
	nextNotice(t, notices, "sync")
	response, err := http.Get(srv.URL + "/_floci/state")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("export: %s %v", response.Status, err)
	}
	response, err = http.Post(srv.URL+"/_floci/state?reset=true", "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("import: %s", response.Status)
	}
	dir, err := directory.NewService(context.Background(), opts...)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dir.Groups.Insert(&directory.Group{Email: "imported@example.test", Name: "Imported"}).Do(); err != nil {
		t.Fatal(err)
	}
	if got := nextNotice(t, notices, "CREATE_GROUP"); got.Get("X-Goog-Message-Number") != "2" {
		t.Fatalf("import lost channel sequence: %v", got)
	}
	if err := rep.Channels.Stop(channel).Do(); err != nil {
		t.Fatal(err)
	}
	noNotice(t, notices)
}

func TestPersistentRejectsCorruptImportsWithoutChangingState(t *testing.T) {
	srv, closeServer := openPersistentTestServer(t, filepath.Join(t.TempDir(), "state.db"), "example.test")
	defer closeServer()
	opts := []option.ClientOption{option.WithEndpoint(srv.URL + "/"), option.WithoutAuthentication()}
	dir, _ := directory.NewService(context.Background(), opts...)
	api, _ := sheets.NewService(context.Background(), opts...)
	group, err := dir.Groups.Insert(&directory.Group{Email: "retained@example.test", Name: "Retained"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	sheet, err := api.Spreadsheets.Create(&sheets.Spreadsheet{}).Do()
	if err != nil {
		t.Fatal(err)
	}
	unit, err := dir.Orgunits.Insert("my_customer", &directory.OrgUnit{Name: "Engineering", ParentOrgUnitPath: "/"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	user, err := dir.Users.Insert(&directory.User{PrimaryEmail: "calendar-owner@example.test", Password: "test-only",
		Name: &directory.UserName{GivenName: "Calendar", FamilyName: "Owner"}}).Do()
	if err != nil {
		t.Fatal(err)
	}
	event := fixtureRequest(t, http.MethodPost, srv.URL+"/_floci/fixtures/calendar/events", map[string]any{
		"ownerUserId": user.Id, "startTime": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		"private": false, "primaryCalendar": true, "hasGuestOrResource": true,
	})
	drive := fixtureRequest(t, http.MethodPost, srv.URL+"/_floci/fixtures/drive/files", map[string]any{"ownerUserId": user.Id, "shared": false})
	if _, err := dir.Users.Update(user.Id, &directory.User{OrgUnitPath: unit.OrgUnitPath}).Do(); err != nil {
		t.Fatal(err)
	}
	spreadsheet := func(s map[string]any) map[string]any {
		return s["spreadsheets"].(map[string]any)[sheet.SpreadsheetId].(map[string]any)
	}
	response, err := http.Get(srv.URL + "/_floci/state")
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name   string
		change func(map[string]any)
	}{
		{"counter rollback", func(s map[string]any) { s["next"] = 0 }},
		{"missing index", func(s map[string]any) { s["emails"] = map[string]any{} }},
		{"nil record", func(s map[string]any) { s["groups"].(map[string]any)[group.Id] = nil }},
		{"duplicate audit identity", func(s map[string]any) {
			activities := s["activities"].([]any)
			s["activities"] = append(activities, activities[0])
		}},
		{"missing spreadsheet tabs", func(s map[string]any) {
			s["spreadsheets"].(map[string]any)[sheet.SpreadsheetId].(map[string]any)["tabs"] = []any{}
		}},
		{"unknown nested spreadsheet field", func(s map[string]any) {
			tab := s["spreadsheets"].(map[string]any)[sheet.SpreadsheetId].(map[string]any)["tabs"].([]any)[0].(map[string]any)
			tab["unknown"] = true
		}},
		{"invalid cell", func(s map[string]any) {
			tab := s["spreadsheets"].(map[string]any)[sheet.SpreadsheetId].(map[string]any)["tabs"].([]any)[0].(map[string]any)
			tab["grid"] = []any{[]any{map[string]any{"bad": "cell"}}}
		}},
		{"invalid grid size", func(s map[string]any) {
			tab := s["spreadsheets"].(map[string]any)[sheet.SpreadsheetId].(map[string]any)["tabs"].([]any)[0].(map[string]any)
			tab["rowCount"] = 0
		}},
		{"unusable sheet ID", func(s map[string]any) {
			sheet := spreadsheet(s)
			sheet["tabs"].([]any)[0].(map[string]any)["id"] = 2147483648
			sheet["nextTabId"] = 2147483649
		}},
		{"unusable chart ID", func(s map[string]any) {
			sheet := spreadsheet(s)
			sheet["tabs"].([]any)[0].(map[string]any)["charts"] = []any{map[string]any{"chartId": 2147483648}}
			sheet["nextChartId"] = 2147483649
		}},
		{"OU path mismatch", func(s map[string]any) {
			units := s["orgUnits"].(map[string]any)["C-example.test"].(map[string]any)
			units[unit.OrgUnitPath].(map[string]any)["data"].(map[string]any)["orgUnitPath"] = "/Different"
		}},
		{"invalid calendar time", func(s map[string]any) {
			s["calendarEvents"].(map[string]any)[event["id"].(string)].(map[string]any)["startTime"] = "invalid"
		}},
		{"drive file without sharing state", func(s map[string]any) {
			delete(s["driveFiles"].(map[string]any)[drive["id"].(string)].(map[string]any), "shared")
		}},
		{"drive file identity mismatch", func(s map[string]any) {
			s["driveFiles"].(map[string]any)[drive["id"].(string)].(map[string]any)["id"] = "other"
		}},
		{"calendar event with non-boolean eligibility", func(s map[string]any) {
			s["calendarEvents"].(map[string]any)[event["id"].(string)].(map[string]any)["primaryCalendar"] = "true"
		}},
		{"user in missing organizational unit", func(s map[string]any) {
			s["users"].(map[string]any)[user.Id].(map[string]any)["data"].(map[string]any)["orgUnitPath"] = "/Missing"
		}},
		{"organizational unit with missing parent", func(s map[string]any) {
			units := s["orgUnits"].(map[string]any)["C-example.test"].(map[string]any)
			units[unit.OrgUnitPath].(map[string]any)["data"].(map[string]any)["parentOrgUnitId"] = "id:missing"
		}},
		{"watch ID with surrounding space", func(s map[string]any) {
			s["watches"] = map[string]any{" padded": map[string]any{
				"channel": map[string]any{"id": " padded", "address": "http://127.0.0.1/hook"}, "kind": "reports",
			}}
		}},
		{"watch token with surrounding space", func(s map[string]any) {
			s["watches"] = map[string]any{"padded": map[string]any{
				"channel": map[string]any{"id": "padded", "address": "http://127.0.0.1/hook", "token": "secret "}, "kind": "reports",
			}}
		}},
		{"exhausted watch sequence", func(s map[string]any) {
			s["watches"] = map[string]any{"exhausted": map[string]any{
				"channel": map[string]any{"id": "exhausted", "address": "http://127.0.0.1/hook"},
				"kind":    "reports", "sequence": json.Number("9223372036854775807"),
			}}
		}},
		{"invalid watch", func(s map[string]any) {
			s["watches"] = map[string]any{"bad": map[string]any{"channel": map[string]any{"id": "bad", "address": "file:///tmp/not-a-callback"}, "kind": "reports"}}
		}},
		{"unknown field", func(s map[string]any) { s["unknown"] = true }},
	} {
		t.Run(test.name, func(t *testing.T) {
			var data map[string]any
			if err := json.Unmarshal(fixture, &data); err != nil {
				t.Fatal(err)
			}
			test.change(data)
			raw, err := json.Marshal(data)
			if err != nil {
				t.Fatal(err)
			}
			request, _ := http.NewRequest(http.MethodPost, srv.URL+"/_floci/state?reset=true", bytes.NewReader(raw))
			response, err := http.DefaultClient.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			response.Body.Close()
			if response.StatusCode != 400 {
				t.Fatalf("corrupt import status=%d", response.StatusCode)
			}
			read, err := dir.Groups.Get(group.Id).Do()
			if err != nil || read.Name != "Retained" {
				t.Fatalf("corrupt import changed existing state: %#v %v", read, err)
			}
		})
	}
	request, _ := http.NewRequest(http.MethodPost, srv.URL+"/_floci/state?reset=true", bytes.NewReader(append(fixture, []byte(" {}")...)))
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 400 {
		t.Fatalf("trailing JSON status=%d", response.StatusCode)
	}
}

func TestPersistentEmptyOrganizationalUnitReadDoesNotPreventSeed(t *testing.T) {
	srv, closeServer := openPersistentTestServer(t, filepath.Join(t.TempDir(), "empty.db"), "example.test")
	defer closeServer()
	dir, _ := directory.NewService(context.Background(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if _, err := dir.Orgunits.List("my_customer").Do(); err != nil {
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
	response, err = http.Post(srv.URL+"/_floci/state", "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("read-only empty list prevented seeding: %d", response.StatusCode)
	}
}

func TestOfficialDirectoryImportedRootIsReadOnly(t *testing.T) {
	srv, stop := openPersistentTestServer(t, filepath.Join(t.TempDir(), "root.db"), "example.test")
	defer stop()
	fixtureRequest(t, http.MethodPost, srv.URL+"/_floci/state", map[string]any{
		"version": 1, "organization": "example.test", "primary": "example.test",
		"orgUnits": map[string]any{"C-example.test": map[string]any{"/": map[string]any{
			"customer": "C-example.test",
			"data":     map[string]any{"orgUnitId": "id:legacy-root", "orgUnitPath": "/", "parentOrgUnitPath": "/", "name": "Root"},
		}}},
	})
	api, err := directory.NewService(t.Context(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	_, err = api.Orgunits.Patch("my_customer", "id:legacy-root", &directory.OrgUnit{Name: "Moved"}).Do()
	wantErrorCode(t, err, http.StatusBadRequest)
	wantErrorCode(t, api.Orgunits.Delete("my_customer", "id:legacy-root").Do(), http.StatusBadRequest)
	got, err := api.Orgunits.Get("my_customer", "id:legacy-root").Do()
	if err != nil || got.OrgUnitPath != "/" || got.Name != "Root" || got.ParentOrgUnitId != "" {
		t.Fatalf("root changed after rejected operations: %#v (%v)", got, err)
	}
	listed, err := api.Orgunits.List("my_customer").Type("allIncludingParent").Do()
	if err != nil || len(listed.OrganizationUnits) != 1 || listed.OrganizationUnits[0].ParentOrgUnitId != "" {
		t.Fatalf("listed root reports a parent: %#v (%v)", listed, err)
	}
}

func TestOfficialDirectoryRootIDSurvivesLegacyCollisionRemoval(t *testing.T) {
	path := filepath.Join(t.TempDir(), "root.db")
	srv, stop := openPersistentTestServer(t, path, "example.test")
	defer func() { stop() }()
	const legacyID = "id:root:C-example.test"
	fixtureRequest(t, http.MethodPost, srv.URL+"/_floci/state", map[string]any{
		"version": 1, "organization": "example.test", "primary": "example.test",
		"orgUnits": map[string]any{"C-example.test": map[string]any{"/Legacy": map[string]any{
			"customer": "C-example.test",
			"data":     map[string]any{"orgUnitId": legacyID, "orgUnitPath": "/Legacy", "name": "Legacy"},
		}}},
	})
	client := func() *directory.Service {
		t.Helper()
		api, err := directory.NewService(t.Context(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
		if err != nil {
			t.Fatal(err)
		}
		return api
	}
	api := client()
	before, err := api.Orgunits.List("my_customer").Type("allIncludingParent").Do()
	if err != nil || len(before.OrganizationUnits) != 2 || before.OrganizationUnits[0].OrgUnitPath != "/" ||
		before.OrganizationUnits[0].OrgUnitId == legacyID {
		t.Fatalf("root with collision: %#v (%v)", before, err)
	}
	rootID := before.OrganizationUnits[0].OrgUnitId
	if err := api.Orgunits.Delete("my_customer", legacyID).Do(); err != nil {
		t.Fatal(err)
	}
	stop()
	srv, stop = openPersistentTestServer(t, path, "example.test")
	api = client()
	got, err := api.Orgunits.Get("my_customer", rootID).Do()
	if err != nil || got.OrgUnitPath != "/" || got.OrgUnitId != rootID {
		t.Fatalf("root after restart: %#v (%v)", got, err)
	}
	_, err = api.Orgunits.Get("my_customer", legacyID).Do()
	wantErrorCode(t, err, http.StatusNotFound)
}

func TestPersistentLegacyFixturesWithoutOptionalFlagsStillOpen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "workspace.db")
	srv, closeServer := openPersistentTestServer(t, path, "example.test")
	dir, err := directory.NewService(t.Context(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	owner, err := dir.Users.Insert(&directory.User{PrimaryEmail: "owner@example.test", Password: "test-only-password",
		Name: &directory.UserName{GivenName: "Owner", FamilyName: "User"}}).Do()
	if err != nil {
		t.Fatal(err)
	}
	fixtureRequest(t, http.MethodPost, srv.URL+"/_floci/fixtures/drive/files", map[string]any{"ownerUserId": owner.Id, "shared": true})
	fixtureRequest(t, http.MethodPost, srv.URL+"/_floci/fixtures/calendar/events", map[string]any{"ownerUserId": owner.Id,
		"startTime": time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "private": false, "primaryCalendar": true, "hasGuestOrResource": false})
	state := fixtureRequest(t, http.MethodGet, srv.URL+"/_floci/state", nil)
	// Earlier versions imported fixtures without the optional flags.
	for _, kind := range []string{"driveFiles", "calendarEvents"} {
		for _, item := range state[kind].(map[string]any) {
			for _, key := range []string{"failTransfer", "hasResource", "resourceReleased"} {
				delete(item.(map[string]any), key)
			}
		}
	}
	importState := func(snapshot map[string]any) int {
		raw, _ := json.Marshal(snapshot)
		resp, err := http.Post(srv.URL+"/_floci/state?reset=true", "application/json", bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := importState(state); code != http.StatusOK {
		t.Fatalf("legacy fixture import = %d", code)
	}
	closeServer()
	srv, closeServer = openPersistentTestServer(t, path, "example.test")
	defer closeServer()
	reopened := fixtureRequest(t, http.MethodGet, srv.URL+"/_floci/state", nil)
	if len(reopened["driveFiles"].(map[string]any)) != 1 || len(reopened["calendarEvents"].(map[string]any)) != 1 {
		t.Fatalf("fixtures after restart: %v %v", reopened["driveFiles"], reopened["calendarEvents"])
	}
	for _, item := range reopened["driveFiles"].(map[string]any) {
		item.(map[string]any)["failTransfer"] = "yes"
	}
	if code := importState(reopened); code != http.StatusBadRequest {
		t.Fatalf("non-boolean optional flag import = %d, want 400", code)
	}
}
