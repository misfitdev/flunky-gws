package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/misfitdev/floci-gws/internal/server"
	datatransfer "google.golang.org/api/admin/datatransfer/v1"
	directory "google.golang.org/api/admin/directory/v1"
	"google.golang.org/api/option"
)

func fixtureRequest(t *testing.T, method, url string, payload map[string]any) map[string]any {
	t.Helper()
	var body *bytes.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		body = bytes.NewReader(encoded)
	} else {
		body = bytes.NewReader(nil)
	}
	req, err := http.NewRequest(method, url, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%s %s: status %d", method, url, resp.StatusCode)
	}
	var result map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestOfficialDataTransferDriveAndCalendarOwnership(t *testing.T) {
	srv := httptest.NewServer(server.Handler())
	defer srv.Close()
	ctx := context.Background()
	dir, err := directory.NewService(ctx, option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	api, err := datatransfer.NewService(ctx, option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	oldOwner, err := dir.Users.Insert(&directory.User{Password: "test-only-password", PrimaryEmail: "old@example.test", Name: &directory.UserName{GivenName: "Old", FamilyName: "Owner"}}).Do()
	if err != nil {
		t.Fatal(err)
	}
	newOwner, err := dir.Users.Insert(&directory.User{Password: "test-only-password", PrimaryEmail: "new@example.test", Name: &directory.UserName{GivenName: "New", FamilyName: "Owner"}}).Do()
	if err != nil {
		t.Fatal(err)
	}
	applications, err := api.Applications.List().Do()
	if err != nil || len(applications.Applications) != 2 {
		t.Fatalf("applications.list = %#v, %v", applications, err)
	}
	firstPage, err := api.Applications.List().MaxResults(1).Do()
	if err != nil || len(firstPage.Applications) != 1 || firstPage.NextPageToken == "" {
		t.Fatalf("applications first page = %#v, %v", firstPage, err)
	}
	lastPage, err := api.Applications.List().MaxResults(1).PageToken(firstPage.NextPageToken).Do()
	if err != nil || len(lastPage.Applications) != 1 || lastPage.Applications[0].Id == firstPage.Applications[0].Id {
		t.Fatalf("applications last page = %#v, %v", lastPage, err)
	}
	for _, id := range []int64{435070579839, 55656082996} {
		if application, err := api.Applications.Get(id).Do(); err != nil || application.Id != id || len(application.TransferParams) != 1 {
			t.Fatalf("applications.get(%d) = %#v, %v", id, application, err)
		}
	}
	driveURL := srv.URL + "/_floci/fixtures/drive/files"
	calendarURL := srv.URL + "/_floci/fixtures/calendar/events"
	privateFile := fixtureRequest(t, http.MethodPost, driveURL, map[string]any{"ownerUserId": oldOwner.Id, "shared": false})
	sharedFile := fixtureRequest(t, http.MethodPost, driveURL, map[string]any{"ownerUserId": oldOwner.Id, "shared": true})
	future := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	past := time.Now().Add(-24 * time.Hour).UTC().Format(time.RFC3339)
	event := func(start string, private, primary, guest, resource bool) map[string]any {
		return fixtureRequest(t, http.MethodPost, calendarURL, map[string]any{
			"ownerUserId": oldOwner.Id, "startTime": start, "private": private,
			"primaryCalendar": primary, "hasGuestOrResource": guest, "hasResource": resource,
		})
	}
	eligible := event(future, false, true, true, true)
	ineligible := []map[string]any{
		event(past, false, true, true, false),
		event(future, true, true, true, false),
		event(future, false, false, true, false),
		event(future, false, true, false, false),
	}
	request := &datatransfer.DataTransfer{
		OldOwnerUserId: oldOwner.Id, NewOwnerUserId: newOwner.Id,
		ApplicationDataTransfers: []*datatransfer.ApplicationDataTransfer{
			{ApplicationId: 55656082996, ApplicationTransferParams: []*datatransfer.ApplicationTransferParam{{Key: "PRIVACY_LEVEL", Value: []string{"PRIVATE", "SHARED"}}}},
			{ApplicationId: 435070579839, ApplicationTransferParams: []*datatransfer.ApplicationTransferParam{{Key: "RELEASE_RESOURCES", Value: []string{"TRUE"}}}},
		},
	}
	created, err := api.Transfers.Insert(request).Do()
	if err != nil || created.Id == "" || created.OverallTransferStatusCode != "COMPLETED" {
		t.Fatalf("transfers.insert = %#v, %v", created, err)
	}
	got, err := api.Transfers.Get(created.Id).Do()
	if err != nil || got.OverallTransferStatusCode != "COMPLETED" || len(got.ApplicationDataTransfers) != 2 {
		t.Fatalf("transfers.get = %#v, %v", got, err)
	}
	for _, item := range []struct {
		base string
		data map[string]any
		want string
	}{
		{driveURL, privateFile, newOwner.Id},
		{driveURL, sharedFile, newOwner.Id},
		{calendarURL, eligible, newOwner.Id},
	} {
		read := fixtureRequest(t, http.MethodGet, item.base+"/"+item.data["id"].(string), nil)
		if read["ownerUserId"] != item.want {
			t.Fatalf("ownership readback = %#v; want %s", read, item.want)
		}
	}
	if read := fixtureRequest(t, http.MethodGet, calendarURL+"/"+eligible["id"].(string), nil); read["resourceReleased"] != true {
		t.Fatalf("calendar resource not released: %#v", read)
	}
	for _, item := range ineligible {
		read := fixtureRequest(t, http.MethodGet, calendarURL+"/"+item["id"].(string), nil)
		if read["ownerUserId"] != oldOwner.Id {
			t.Fatalf("ineligible calendar event moved: %#v", read)
		}
	}
	listed, err := api.Transfers.List().OldOwnerUserId(oldOwner.Id).Status("COMPLETED").Do()
	if err != nil || len(listed.DataTransfers) != 1 || listed.DataTransfers[0].Id != created.Id {
		t.Fatalf("transfers.list = %#v, %v", listed, err)
	}
	if _, err := dir.Users.Patch(oldOwner.Id, &directory.User{Archived: true, Suspended: true}).Do(); err != nil {
		t.Fatal(err)
	}
	if err := dir.Users.Delete(oldOwner.Id).Do(); err != nil {
		t.Fatal(err)
	}
	if read := fixtureRequest(t, http.MethodGet, driveURL+"/"+privateFile["id"].(string), nil); read["ownerUserId"] != newOwner.Id {
		t.Fatalf("ownership lost after old owner deletion: %#v", read)
	}
}

func TestOfficialDataTransferSelectionAndValidation(t *testing.T) {
	srv := httptest.NewServer(server.Handler())
	defer srv.Close()
	ctx := context.Background()
	dir, _ := directory.NewService(ctx, option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	api, _ := datatransfer.NewService(ctx, option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	oldOwner, err := dir.Users.Insert(&directory.User{Password: "test-only-password", PrimaryEmail: "old@example.test", Name: &directory.UserName{GivenName: "Old", FamilyName: "Owner"}}).Do()
	if err != nil {
		t.Fatal(err)
	}
	newOwner, err := dir.Users.Insert(&directory.User{Password: "test-only-password", PrimaryEmail: "new@example.test", Name: &directory.UserName{GivenName: "New", FamilyName: "Owner"}}).Do()
	if err != nil {
		t.Fatal(err)
	}
	driveURL := srv.URL + "/_floci/fixtures/drive/files"
	privateFile := fixtureRequest(t, http.MethodPost, driveURL, map[string]any{"ownerUserId": oldOwner.Id, "shared": false})
	sharedFile := fixtureRequest(t, http.MethodPost, driveURL, map[string]any{"ownerUserId": oldOwner.Id, "shared": true})
	makeRequest := func(oldID, newID string, params ...*datatransfer.ApplicationTransferParam) *datatransfer.DataTransfer {
		return &datatransfer.DataTransfer{OldOwnerUserId: oldID, NewOwnerUserId: newID, ApplicationDataTransfers: []*datatransfer.ApplicationDataTransfer{{ApplicationId: 55656082996, ApplicationTransferParams: params}}}
	}
	for _, invalid := range []*datatransfer.DataTransfer{
		makeRequest("missing", newOwner.Id),
		makeRequest(oldOwner.Id, oldOwner.Id),
		makeRequest(oldOwner.Id, newOwner.Id, &datatransfer.ApplicationTransferParam{Key: "PRIVACY_LEVEL", Value: []string{"UNKNOWN"}}),
		{OldOwnerUserId: oldOwner.Id, NewOwnerUserId: newOwner.Id, ApplicationDataTransfers: []*datatransfer.ApplicationDataTransfer{{ApplicationId: 123}}},
	} {
		if _, err := api.Transfers.Insert(invalid).Do(); err == nil {
			t.Fatalf("invalid transfer accepted: %#v", invalid)
		}
	}
	if listed, err := api.Transfers.List().Do(); err != nil || len(listed.DataTransfers) != 0 {
		t.Fatalf("invalid request created transfer: %#v, %v", listed, err)
	}
	created, err := api.Transfers.Insert(makeRequest(oldOwner.Id, newOwner.Id)).Do()
	if err != nil || created.OverallTransferStatusCode != "COMPLETED" {
		t.Fatalf("default SHARED transfer = %#v, %v", created, err)
	}
	for _, item := range []struct {
		data  map[string]any
		owner string
	}{{privateFile, oldOwner.Id}, {sharedFile, newOwner.Id}} {
		read := fixtureRequest(t, http.MethodGet, driveURL+"/"+item.data["id"].(string), nil)
		if read["ownerUserId"] != item.owner {
			t.Fatalf("default selection = %#v, want owner %s", read, item.owner)
		}
	}
	empty, err := api.Transfers.Insert(makeRequest(oldOwner.Id, newOwner.Id)).Do()
	if err != nil || empty.OverallTransferStatusCode != "COMPLETED" {
		t.Fatalf("empty transfer = %#v, %v", empty, err)
	}
	firstPage, err := api.Transfers.List().MaxResults(1).Status("COMPLETED").Do()
	if err != nil || len(firstPage.DataTransfers) != 1 || firstPage.NextPageToken == "" {
		t.Fatalf("transfers first page = %#v, %v", firstPage, err)
	}
	lastPage, err := api.Transfers.List().MaxResults(1).PageToken(firstPage.NextPageToken).Do()
	if err != nil || len(lastPage.DataTransfers) != 1 || lastPage.DataTransfers[0].Id == firstPage.DataTransfers[0].Id {
		t.Fatalf("transfers last page = %#v, %v", lastPage, err)
	}
	privateOnly, err := api.Transfers.Insert(makeRequest(oldOwner.Id, newOwner.Id, &datatransfer.ApplicationTransferParam{Key: "PRIVACY_LEVEL", Value: []string{"PRIVATE"}})).Do()
	if err != nil || privateOnly.OverallTransferStatusCode != "COMPLETED" {
		t.Fatalf("PRIVATE transfer = %#v, %v", privateOnly, err)
	}
	if read := fixtureRequest(t, http.MethodGet, driveURL+"/"+privateFile["id"].(string), nil); read["ownerUserId"] != newOwner.Id {
		t.Fatalf("PRIVATE selection missed private file: %#v", read)
	}
	retainedFile := fixtureRequest(t, http.MethodPost, driveURL, map[string]any{"ownerUserId": oldOwner.Id, "shared": false})
	if err := dir.Users.Delete(oldOwner.Id).Do(); err != nil {
		t.Fatal(err)
	}
	if read := fixtureRequest(t, http.MethodGet, driveURL+"/"+retainedFile["id"].(string), nil); read["ownerUserId"] != oldOwner.Id {
		t.Fatalf("users.delete implicitly transferred file: %#v", read)
	}
	if _, err := api.Transfers.Insert(makeRequest(oldOwner.Id, newOwner.Id)).Do(); err == nil || !strings.Contains(fmt.Sprint(err), "invalid transfer owners") {
		t.Fatalf("deleted owner transfer = %v", err)
	}
}

func TestOfficialDataTransferPartialFailureAndCalendarDefault(t *testing.T) {
	srv := httptest.NewServer(server.Handler())
	defer srv.Close()
	ctx := context.Background()
	dir, err := directory.NewService(ctx, option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	api, err := datatransfer.NewService(ctx, option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	oldOwner, err := dir.Users.Insert(&directory.User{Password: "test-only-password", PrimaryEmail: "source@example.test", Name: &directory.UserName{GivenName: "Source", FamilyName: "User"}}).Do()
	if err != nil {
		t.Fatal(err)
	}
	newOwner, err := dir.Users.Insert(&directory.User{Password: "test-only-password", PrimaryEmail: "destination@example.test", Name: &directory.UserName{GivenName: "Destination", FamilyName: "User"}}).Do()
	if err != nil {
		t.Fatal(err)
	}
	driveURL := srv.URL + "/_floci/fixtures/drive/files"
	calendarURL := srv.URL + "/_floci/fixtures/calendar/events"
	blocked := fixtureRequest(t, http.MethodPost, driveURL, map[string]any{"ownerUserId": oldOwner.Id, "shared": true, "failTransfer": true})
	event := fixtureRequest(t, http.MethodPost, calendarURL, map[string]any{
		"ownerUserId": oldOwner.Id, "startTime": time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339),
		"private": false, "primaryCalendar": true, "hasGuestOrResource": true, "hasResource": true,
	})
	created, err := api.Transfers.Insert(&datatransfer.DataTransfer{
		OldOwnerUserId: oldOwner.Id, NewOwnerUserId: newOwner.Id,
		ApplicationDataTransfers: []*datatransfer.ApplicationDataTransfer{{ApplicationId: 55656082996}, {ApplicationId: 435070579839}},
	}).Do()
	if err != nil || created.OverallTransferStatusCode != "FAILED" || len(created.ApplicationDataTransfers) != 2 || created.ApplicationDataTransfers[0].ApplicationTransferStatus != "FAILED" || created.ApplicationDataTransfers[1].ApplicationTransferStatus != "COMPLETED" {
		t.Fatalf("partial failure = %#v, %v", created, err)
	}
	if read := fixtureRequest(t, http.MethodGet, driveURL+"/"+blocked["id"].(string), nil); read["ownerUserId"] != oldOwner.Id {
		t.Fatalf("failed Drive application moved ownership: %#v", read)
	}
	if read := fixtureRequest(t, http.MethodGet, calendarURL+"/"+event["id"].(string), nil); read["ownerUserId"] != newOwner.Id || read["resourceReleased"] != false {
		t.Fatalf("Calendar default transfer = %#v", read)
	}
	listed, err := api.Transfers.List().Status("FAILED").Do()
	if err != nil || len(listed.DataTransfers) != 1 || listed.DataTransfers[0].Id != created.Id {
		t.Fatalf("failed transfer listing = %#v, %v", listed, err)
	}
}
