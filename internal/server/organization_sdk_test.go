package server_test

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/misfitdev/floci-gws/internal/server"
	directory "google.golang.org/api/admin/directory/v1"
	"google.golang.org/api/option"
)

func TestConfiguredOrganizationBoundaryWithOfficialDirectoryClient(t *testing.T) {
	if _, err := server.HandlerForOrganization(""); err == nil {
		t.Fatal("empty configured organization accepted")
	}
	handler, err := server.HandlerForOrganization("Example.Test")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(handler)
	defer srv.Close()
	dir, err := directory.NewService(context.Background(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	group, err := dir.Groups.Insert(&directory.Group{Name: "floci-gcp-local", Email: "floci-gcp-local@example.test"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dir.Users.Insert(&directory.User{Password: "test-only-password", PrimaryEmail: "local@example.test", Name: &directory.UserName{GivenName: "Local", FamilyName: "User"}}).Do(); err != nil {
		t.Fatal(err)
	}
	if _, err := dir.Members.Insert(group.Id, &directory.Member{Email: "outside@other.test", Role: "MEMBER"}).Do(); err != nil {
		t.Fatalf("external group member was rejected: %v", err)
	}
	if _, err := dir.Groups.Insert(&directory.Group{Name: "floci-gcp-foreign", Email: "floci-gcp-foreign@other.test"}).Do(); err == nil {
		t.Fatal("foreign group creation succeeded")
	}
	if _, err := dir.Users.Insert(&directory.User{Password: "test-only-password", PrimaryEmail: "foreign@other.test", Name: &directory.UserName{GivenName: "Foreign", FamilyName: "User"}}).Do(); err == nil {
		t.Fatal("foreign user creation succeeded")
	}
	if _, err := dir.Groups.List().Domain("other.test").Do(); err == nil {
		t.Fatal("foreign domain group list succeeded")
	}
	if _, err := dir.Orgunits.Insert("C-other.test", &directory.OrgUnit{Name: "Foreign", ParentOrgUnitPath: "/"}).Do(); err == nil {
		t.Fatal("foreign customer organizational unit creation succeeded")
	}
	groups, err := dir.Groups.List().Customer("my_customer").Do()
	if err != nil || len(groups.Groups) != 1 || groups.Groups[0].Id != group.Id {
		t.Fatalf("configured customer list = %#v, %v", groups, err)
	}
}
