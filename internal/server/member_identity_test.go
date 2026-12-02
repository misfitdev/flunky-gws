package server_test

import (
	"net/http"
	"path/filepath"
	"testing"

	directory "google.golang.org/api/admin/directory/v1"
	"google.golang.org/api/option"
)

func TestOfficialDirectoryEmailOnlyMembershipIdentitySurvivesRestart(t *testing.T) {
	const primary = "late-user@example.test"
	const alternate = "late-alias@example.test"
	path := filepath.Join(t.TempDir(), "members.db")
	srv, closeServer := openPersistentTestServer(t, path, "example.test")
	defer func() { closeServer() }()
	newClient := func() *directory.Service {
		t.Helper()
		api, err := directory.NewService(t.Context(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
		if err != nil {
			t.Fatal(err)
		}
		return api
	}
	api := newClient()
	parent, err := api.Groups.Insert(&directory.Group{Email: "parent@example.test", Name: "Parent"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	child, err := api.Groups.Insert(&directory.Group{Email: "child@example.test", Name: "Child"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := api.Members.Insert(parent.Id, &directory.Member{Email: child.Email, Type: "GROUP"}).Do(); err != nil {
		t.Fatal(err)
	}
	member, err := api.Members.Insert(child.Id, &directory.Member{Email: primary}).Do()
	if err != nil {
		t.Fatal(err)
	}
	user, err := api.Users.Insert(&directory.User{PrimaryEmail: primary, Password: "test-only-password",
		Name: &directory.UserName{GivenName: "Later", FamilyName: "User"}}).Do()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := api.Users.Aliases.Insert(user.Id, &directory.Alias{Alias: alternate}).Do(); err != nil {
		t.Fatal(err)
	}

	patched, err := api.Members.Patch(child.Id, alternate, &directory.Member{Role: "MANAGER"}).Do()
	if err != nil || patched.Id != member.Id || patched.Role != "MANAGER" {
		t.Fatalf("patch through alias: %#v (%v)", patched, err)
	}
	updated, err := api.Members.Update(child.Id, user.Id, &directory.Member{Role: "OWNER"}).Do()
	if err != nil || updated.Id != member.Id || updated.Role != "OWNER" {
		t.Fatalf("update through Directory user ID: %#v (%v)", updated, err)
	}
	for _, address := range []string{primary, alternate} {
		_, err := api.Members.Insert(child.Id, &directory.Member{Email: address}).Do()
		wantErrorCode(t, err, http.StatusConflict)
	}
	members, err := api.Members.List(child.Id).Do()
	if err != nil || len(members.Members) != 1 || members.Members[0].Id != member.Id {
		t.Fatalf("member list: %#v (%v)", members, err)
	}
	closeServer()
	srv, closeServer = openPersistentTestServer(t, path, "example.test")
	api = newClient()

	for _, key := range []string{primary, alternate, member.Id, user.Id} {
		got, err := api.Members.Get(child.Id, key).Do()
		if err != nil || got.Id != member.Id || got.Role != "OWNER" {
			t.Fatalf("get %q after restart: %#v (%v)", key, got, err)
		}
		nested, err := api.Members.HasMember(parent.Id, key).Do()
		if err != nil || !nested.IsMember {
			t.Fatalf("nested membership for %q after restart: %#v (%v)", key, nested, err)
		}
	}
	if err := api.Members.Delete(child.Id, alternate).Do(); err != nil {
		t.Fatal(err)
	}
	_, err = api.Members.Get(child.Id, member.Id).Do()
	wantErrorCode(t, err, http.StatusNotFound)
}
