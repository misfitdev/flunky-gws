package server_test

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/misfitdev/floci-gws/internal/server"
	directory "google.golang.org/api/admin/directory/v1"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
	"google.golang.org/api/sheets/v4"
)

func TestOfficialPartialResponsesAndRejectedMutation(t *testing.T) {
	srv := httptest.NewServer(server.Handler())
	defer srv.Close()
	opts := []option.ClientOption{option.WithEndpoint(srv.URL + "/"), option.WithoutAuthentication()}
	dir, err := directory.NewService(context.Background(), opts...)
	if err != nil {
		t.Fatal(err)
	}
	group, err := dir.Groups.Insert(&directory.Group{Email: "fields@example.test", Name: "Original", Description: "Private description"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	read, err := dir.Groups.Get(group.Id).Fields("id,email").Do()
	if err != nil || read.Id != group.Id || read.Email != group.Email || read.Name != "" || read.Description != "" || read.Kind != "" {
		t.Fatalf("projected group: %#v %v", read, err)
	}
	list, err := dir.Groups.List().Customer("my_customer").Fields("groups(id,email),nextPageToken").Do()
	if err != nil || len(list.Groups) != 1 || list.Groups[0].Name != "" || list.Kind != "" {
		t.Fatalf("nested collection: %#v %v", list, err)
	}
	for _, fields := range []string{"unknown", "id,", "groups(", "id(unknown)", "id,id(unknown)"} {
		_, err := dir.Groups.Patch(group.Id, &directory.Group{Name: "Must not commit"}).Fields(googleapi.Field(fields)).Do()
		wantErrorCode(t, err, 400)
	}
	read, err = dir.Groups.Get(group.Id).Do()
	if err != nil || read.Name != "Original" {
		t.Fatalf("invalid fields mutated state: %#v %v", read, err)
	}
	api, err := sheets.NewService(context.Background(), opts...)
	if err != nil {
		t.Fatal(err)
	}
	created, err := api.Spreadsheets.Create(&sheets.Spreadsheet{Properties: &sheets.SpreadsheetProperties{Title: "Fields"}}).Fields("spreadsheetId,sheets/properties(sheetId,title)").Do()
	if err != nil || created.SpreadsheetId == "" || created.Properties != nil || len(created.Sheets) != 1 || created.Sheets[0].Properties.Title != "Sheet1" || created.Sheets[0].Properties.GridProperties != nil {
		t.Fatalf("spreadsheet fields: %#v %v", created, err)
	}
	full, err := api.Spreadsheets.Get(created.SpreadsheetId).Fields("*").Do()
	if err != nil || full.Properties.Title != "Fields" {
		t.Fatalf("wildcard projection: %#v %v", full, err)
	}
}
