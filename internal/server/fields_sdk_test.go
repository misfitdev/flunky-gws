package server_test

import (
	"context"
	"encoding/json"
	"net/http"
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
	for _, fields := range []string{"unknown", "id,", "groups(", "id(unknown)", "id,id(unknown)", "*,*/noSuchField"} {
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
	selected, err := api.Spreadsheets.Get(created.SpreadsheetId).Fields("sheets/*/title").Do()
	if err != nil || selected.Properties != nil || len(selected.Sheets) != 1 ||
		selected.Sheets[0].Properties == nil || selected.Sheets[0].Properties.Title != "Sheet1" {
		t.Fatalf("wildcard descendant projection: %#v %v", selected, err)
	}
}

func TestOfficialDirectoryFieldsForNestedOUAndAliasLists(t *testing.T) {
	handler, err := server.HandlerForOrganization("example.test")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(handler)
	defer srv.Close()
	api, err := directory.NewService(t.Context(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	const customer = "my_customer"
	root, err := api.Orgunits.Insert(customer, &directory.OrgUnit{Name: "Engineering", ParentOrgUnitPath: "/"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	child, err := api.Orgunits.Insert(customer, &directory.OrgUnit{Name: "Platform", ParentOrgUnitPath: root.OrgUnitPath}).Do()
	if err != nil {
		t.Fatal(err)
	}
	ou, err := api.Orgunits.Get(customer, "Engineering/Platform").Fields("orgUnitId,orgUnitPath").Do()
	if err != nil || ou.OrgUnitId != child.OrgUnitId || ou.OrgUnitPath != "/Engineering/Platform" || ou.Name != "" {
		t.Fatalf("nested projected OU: %#v (%v)", ou, err)
	}
	ou, err = api.Orgunits.Patch(customer, "Engineering/Platform", &directory.OrgUnit{Description: "Platform team"}).
		Fields("orgUnitId,description").Do()
	if err != nil || ou.OrgUnitId != child.OrgUnitId || ou.Description != "Platform team" || ou.OrgUnitPath != "" {
		t.Fatalf("nested projected OU patch: %#v (%v)", ou, err)
	}

	group, err := api.Groups.Insert(&directory.Group{Email: "group@example.test", Name: "Group"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	// The generated list call omits the optional trailing slash.
	raw, err := srv.Client().Get(srv.URL + "/admin/directory/v1/groups/?customer=my_customer&fields=groups%28email%29")
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Body.Close()
	var projected directory.Groups
	if err := json.NewDecoder(raw.Body).Decode(&projected); err != nil || raw.StatusCode != http.StatusOK ||
		len(projected.Groups) != 1 || projected.Groups[0].Email != group.Email || projected.Groups[0].Name != "" {
		t.Fatalf("projected collection with trailing slash: HTTP %d: %#v (%v)", raw.StatusCode, projected, err)
	}
	user, err := api.Users.Insert(&directory.User{PrimaryEmail: "user@example.test", Password: "test-only-password",
		Name: &directory.UserName{GivenName: "Alias", FamilyName: "Owner"}}).Do()
	if err != nil {
		t.Fatal(err)
	}
	groupAlias := &directory.Alias{Alias: "group-alias@example.test"}
	userAlias := &directory.Alias{Alias: "user-alias@example.test"}
	if _, err := api.Groups.Aliases.Insert(group.Id, groupAlias).Do(); err != nil {
		t.Fatal(err)
	}
	if _, err := api.Users.Aliases.Insert(user.Id, userAlias).Do(); err != nil {
		t.Fatal(err)
	}
	check := func(result *directory.Aliases, err error, address, primary string) {
		t.Helper()
		if err != nil || result.Kind != "" || len(result.Aliases) != 1 {
			t.Fatalf("alias list: %#v (%v)", result, err)
		}
		alias, ok := result.Aliases[0].(map[string]any)
		if !ok || len(alias) != 2 || alias["alias"] != address || alias["primaryEmail"] != primary {
			t.Fatalf("projected alias: %#v", result.Aliases[0])
		}
	}
	groupList, err := api.Groups.Aliases.List(group.Id).Fields("aliases(alias,primaryEmail)").Do()
	check(groupList, err, groupAlias.Alias, group.Email)
	userList, err := api.Users.Aliases.List(user.Id).Fields("aliases(alias,primaryEmail)").Do()
	check(userList, err, userAlias.Alias, user.PrimaryEmail)
	_, err = api.Users.Aliases.List(user.Id).Fields("aliases(unknown)").Do()
	wantErrorCode(t, err, 400)
}
