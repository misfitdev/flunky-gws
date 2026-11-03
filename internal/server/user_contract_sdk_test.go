package server_test

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/misfitdev/floci-gws/internal/server"
	directory "google.golang.org/api/admin/directory/v1"
	"google.golang.org/api/option"
)

func TestOfficialUserCreationAndSparseUpdateContract(t *testing.T) {
	srv := httptest.NewServer(server.Handler())
	defer srv.Close()
	api, err := directory.NewService(context.Background(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ name, password string }{
		{"missing password", ""}, {"short password", "short"}, {"long password", strings.Repeat("x", 101)}, {"non-ascii password", "non-ascii-密码"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := api.Users.Insert(&directory.User{PrimaryEmail: "rejected@example.test", Name: &directory.UserName{GivenName: "Rejected", FamilyName: "User"}, Password: test.password}).Do()
			wantErrorCode(t, err, 400)
		})
	}
	user, err := api.Users.Insert(&directory.User{PrimaryEmail: "original@example.test", Name: &directory.UserName{GivenName: "Ada", FamilyName: "Lovelace", FullName: "Forged name"}, Password: "test-only-password", RecoveryEmail: "recovery@example.test", ExternalIds: []map[string]any{{"type": "custom", "customType": "person_id", "value": "person-123"}}}).Do()
	if err != nil || user.Name.FullName != "Ada Lovelace" || user.Password != "" {
		t.Fatalf("create readback: %#v %v", user, err)
	}
	group, err := api.Groups.Insert(&directory.Group{Email: "team@example.test", Name: "Team"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := api.Members.Insert(group.Id, &directory.Member{Email: user.PrimaryEmail}).Do(); err != nil {
		t.Fatal(err)
	}
	updated, err := api.Users.Update(user.Id, &directory.User{Name: &directory.UserName{GivenName: "Augusta"}}).Do()
	if err != nil || updated.Name.FullName != "Augusta Lovelace" || updated.RecoveryEmail != user.RecoveryEmail || updated.ExternalIds == nil {
		t.Fatalf("sparse PUT lost fields: %#v %v", updated, err)
	}
	updated, err = api.Users.Patch(user.Id, &directory.User{PrimaryEmail: "renamed@example.test"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	old, err := api.Users.Get("original@example.test").Do()
	if err != nil || old.PrimaryEmail != updated.PrimaryEmail {
		t.Fatalf("former primary alias: %#v %v", old, err)
	}
	member, err := api.Members.Get(group.Id, user.Id).Do()
	if err != nil || member.Email != updated.PrimaryEmail {
		t.Fatalf("renamed member readback: %#v %v", member, err)
	}
	_, err = api.Users.Insert(&directory.User{PrimaryEmail: "original@example.test", Name: &directory.UserName{GivenName: "Duplicate", FamilyName: "User"}, Password: "test-only-password"}).Do()
	wantErrorCode(t, err, 409)
	_, err = api.Users.Patch(user.Id, &directory.User{Name: &directory.UserName{GivenName: strings.Repeat("x", 61)}}).Do()
	wantErrorCode(t, err, 400)
	read, err := api.Users.Get(user.Id).Do()
	if err != nil || read.Name.FullName != "Augusta Lovelace" {
		t.Fatalf("rejected name changed state: %#v %v", read, err)
	}
}
