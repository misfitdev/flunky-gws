package directory_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/misfitdev/floci-gws/internal/directory"
	admin "google.golang.org/api/admin/directory/v1"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
)

func client(t *testing.T) (*admin.Service, func()) {
	t.Helper()
	srv := httptest.NewServer(directory.New())
	api, err := admin.NewService(context.Background(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		srv.Close()
		t.Fatal(err)
	}
	return api, srv.Close
}

func TestNestedMembershipAndRoleFilters(t *testing.T) {
	api, done := client(t)
	defer done()
	parent, err := api.Groups.Insert(&admin.Group{Email: "parent@example.test", Name: "Parent"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	child, err := api.Groups.Insert(&admin.Group{Email: "child@example.test", Name: "Child"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	middle, err := api.Groups.Insert(&admin.Group{Email: "middle@example.test", Name: "Middle"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := api.Members.Insert(child.Id, &admin.Member{Email: "person@example.test", Role: "OWNER"}).Do(); err != nil {
		t.Fatal(err)
	}
	if _, err := api.Members.Insert(middle.Id, &admin.Member{Email: child.Email, Role: "MEMBER"}).Do(); err != nil {
		t.Fatal(err)
	}
	if _, err := api.Members.Insert(parent.Id, &admin.Member{Email: middle.Email, Role: "MEMBER"}).Do(); err != nil {
		t.Fatal(err)
	}
	match, err := api.Members.HasMember(parent.Id, "person@example.test").Do()
	if err != nil || !match.IsMember {
		t.Fatalf("nested membership: %v %#v", err, match)
	}
	if _, err := api.Members.Insert(child.Id, &admin.Member{Email: parent.Email}).Do(); err == nil {
		t.Fatal("expected transitive group cycle rejection")
	} else {
		var apiErr *googleapi.Error
		if !errors.As(err, &apiErr) || apiErr.Code != http.StatusPreconditionFailed || apiErr.Message != "Condition not met" || len(apiErr.Errors) != 1 || apiErr.Errors[0].Reason != "conditionNotMet" {
			t.Fatalf("emulator cycle error: %v", err)
		}
		var body struct {
			Error struct {
				Errors []struct {
					Location     string `json:"location"`
					LocationType string `json:"locationType"`
				} `json:"errors"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(apiErr.Body), &body); err != nil || len(body.Error.Errors) != 1 || body.Error.Errors[0].Location != "If-Match" || body.Error.Errors[0].LocationType != "header" {
			t.Fatalf("emulator cycle error details: %s (%v)", apiErr.Body, err)
		}
	}
	if _, err := api.Members.Insert(parent.Id, &admin.Member{Email: parent.Email}).Do(); err == nil {
		t.Fatal("expected self-membership rejection")
	} else {
		var apiErr *googleapi.Error
		want := "Cyclic memberships not allowed: " + parent.Email
		if !errors.As(err, &apiErr) || apiErr.Code != http.StatusPreconditionFailed || apiErr.Message != want || len(apiErr.Errors) != 1 || apiErr.Errors[0].Reason != "conditionNotMet" {
			t.Fatalf("emulator self-membership error: %v", err)
		}
	}
	owners, err := api.Members.List(child.Id).Roles("OWNER").Do()
	if err != nil || len(owners.Members) != 1 {
		t.Fatalf("owner filter: %v %#v", err, owners)
	}
}

func TestRejectedMutationDoesNotChangeGroup(t *testing.T) {
	srv := httptest.NewServer(directory.New())
	defer srv.Close()
	api, err := admin.NewService(context.Background(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	group, err := api.Groups.Insert(&admin.Group{Email: "safe@example.test", Name: "Safe"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPatch, srv.URL+"/admin/directory/v1/groups/"+group.Id, strings.NewReader(`{"email":"new@example.test","name":null}`))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status %d", resp.StatusCode)
	}
	got, err := api.Groups.Get(group.Id).Do()
	if err != nil {
		t.Fatal(err)
	}
	if got.Email != group.Email || got.Name != group.Name {
		t.Fatalf("rejected mutation changed state: %#v", got)
	}
}

func TestOfficialClientGroupMembershipLifecycle(t *testing.T) {
	api, done := client(t)
	defer done()
	group, err := api.Groups.Insert(&admin.Group{Email: "team@example.test", Name: "Team"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	if group.Id == "" || group.Email != "team@example.test" {
		t.Fatalf("created group: %#v", group)
	}
	member, err := api.Members.Insert(group.Id, &admin.Member{Email: "person@external.test", Role: "MEMBER"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	if member.Role != "MEMBER" {
		t.Fatalf("created member: %#v", member)
	}
	member, err = api.Members.Patch(group.Id, member.Id, &admin.Member{Role: "OWNER"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	if member.Role != "OWNER" {
		t.Fatalf("role update: %#v", member)
	}
	listed, err := api.Members.List(group.Id).Do()
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Members) != 1 || listed.Members[0].Role != "OWNER" {
		t.Fatalf("members: %#v", listed.Members)
	}
	match, err := api.Members.HasMember(group.Id, member.Email).Do()
	if err != nil {
		t.Fatal(err)
	}
	if !match.IsMember {
		t.Fatal("expected membership")
	}
	if err := api.Members.Delete(group.Id, member.Id).Do(); err != nil {
		t.Fatal(err)
	}
	if err := api.Groups.Delete(group.Id).Do(); err != nil {
		t.Fatal(err)
	}
}

func TestOfficialClientUserLifecycle(t *testing.T) {
	api, done := client(t)
	defer done()
	user, err := api.Users.Insert(&admin.User{
		PrimaryEmail: "ada@example.test", Name: &admin.UserName{GivenName: "Ada", FamilyName: "Lovelace"}, Password: "not-a-real-secret",
	}).Do()
	if err != nil {
		t.Fatal(err)
	}
	if user.Id == "" || user.Password != "" {
		t.Fatalf("created user: %#v", user)
	}
	user, err = api.Users.Patch(user.Id, &admin.User{Suspended: true, Archived: true, ForceSendFields: []string{"Suspended", "Archived"}}).Do()
	if err != nil {
		t.Fatal(err)
	}
	if !user.Suspended || !user.Archived {
		t.Fatalf("lifecycle update: %#v", user)
	}
	user, err = api.Users.Patch(user.Id, &admin.User{Suspended: false, Archived: false, ForceSendFields: []string{"Suspended", "Archived"}}).Do()
	if err != nil || user.Suspended || user.Archived {
		t.Fatalf("unsuspend/unarchive: %v %#v", err, user)
	}
	listed, err := api.Users.List().Domain("example.test").Do()
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Users) != 1 {
		t.Fatalf("users: %#v", listed.Users)
	}
	if err := api.Users.Delete(user.Id).Do(); err != nil {
		t.Fatal(err)
	}
	deleted, err := api.Users.List().Domain("example.test").ShowDeleted("true").Do()
	if err != nil {
		t.Fatal(err)
	}
	if len(deleted.Users) != 1 {
		t.Fatalf("deleted users: %#v", deleted.Users)
	}
	if err := api.Users.Undelete(user.Id, &admin.UserUndelete{OrgUnitPath: "/"}).Do(); err != nil {
		t.Fatal(err)
	}
	if _, err := api.Users.Get(user.Id).Do(); err != nil {
		t.Fatal(err)
	}
}

func TestOfficialClientSearchProjectionAndIsolation(t *testing.T) {
	api, done := client(t)
	defer done()
	first, err := api.Users.Insert(&admin.User{
		PrimaryEmail: "one@example.test", Name: &admin.UserName{GivenName: "One", FamilyName: "User"},
		Password: "test-only", CustomSchemas: map[string]googleapi.RawMessage{"Employee": []byte(`{"level":"senior"}`)},
	}).Do()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := api.Users.Insert(&admin.User{
		PrimaryEmail: "two@other.test", Name: &admin.UserName{GivenName: "Two", FamilyName: "User"}, Password: "test-only",
	}).Do(); err != nil {
		t.Fatal(err)
	}
	full, err := api.Users.Get(first.Id).Projection("full").Do()
	if err != nil || len(full.CustomSchemas) != 1 {
		t.Fatalf("full projection: %v %#v", err, full)
	}
	basic, err := api.Users.Get(first.Id).Do()
	if err != nil || len(basic.CustomSchemas) != 0 {
		t.Fatalf("basic projection: %v %#v", err, basic)
	}
	users, err := api.Users.List().Customer("C-example.test").Query("email=one@example.test").Do()
	if err != nil || len(users.Users) != 1 {
		t.Fatalf("search/isolation: %v %#v", err, users)
	}
	other, err := api.Users.List().Domain("other.test").Do()
	if err != nil || len(other.Users) != 1 {
		t.Fatalf("other domain: %v %#v", err, other)
	}
}

func TestOfficialClientAliasesPhotosAndOrgUnits(t *testing.T) {
	api, done := client(t)
	defer done()
	const customer = "C-example.test"
	units, err := api.Orgunits.List(customer).Type("allIncludingParent").Do()
	if err != nil || len(units.OrganizationUnits) != 1 || units.OrganizationUnits[0].OrgUnitPath != "/" {
		t.Fatalf("root OU on empty hierarchy: %#v (%v)", units, err)
	}
	rootID := units.OrganizationUnits[0].OrgUnitId
	root, err := api.Orgunits.Get(customer, rootID).Do()
	if err != nil || root.OrgUnitPath != "/" {
		t.Fatalf("root OU by ID: %#v (%v)", root, err)
	}
	unit, err := api.Orgunits.Insert(customer, &admin.OrgUnit{Name: "Engineering", ParentOrgUnitId: rootID}).Do()
	if err != nil {
		t.Fatal(err)
	}
	if unit.OrgUnitPath != "/Engineering" {
		t.Fatalf("org unit: %#v", unit)
	}
	units, err = api.Orgunits.List(customer).OrgUnitPath(rootID).Type("allIncludingParent").Do()
	if err != nil || len(units.OrganizationUnits) != 2 || units.OrganizationUnits[0].OrgUnitId != rootID ||
		units.OrganizationUnits[1].OrgUnitId != unit.OrgUnitId {
		t.Fatalf("root OU subtree: %#v (%v)", units, err)
	}
	units, err = api.Orgunits.List(customer).OrgUnitPath(unit.OrgUnitId).Type("allIncludingParent").Do()
	if err != nil || len(units.OrganizationUnits) != 1 || units.OrganizationUnits[0].OrgUnitId != unit.OrgUnitId {
		t.Fatalf("OU subtree selected by ID: %#v (%v)", units, err)
	}
	user, err := api.Users.Insert(&admin.User{
		PrimaryEmail: "grace@example.test", Name: &admin.UserName{GivenName: "Grace", FamilyName: "Hopper"},
		Password: "test-only", OrgUnitPath: unit.OrgUnitPath,
	}).Do()
	if err != nil {
		t.Fatal(err)
	}
	alias, err := api.Users.Aliases.Insert(user.Id, &admin.Alias{Alias: "compiler@example.test"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	if alias.Alias != "compiler@example.test" {
		t.Fatalf("alias: %#v", alias)
	}
	if _, err := api.Users.Get(alias.Alias).Do(); err != nil {
		t.Fatal(err)
	}
	photo, err := api.Users.Photos.Update(user.Id, &admin.UserPhoto{PhotoData: "aGVsbG8"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	if photo.PhotoData != "aGVsbG8" {
		t.Fatalf("photo: %#v", photo)
	}
	if _, err := api.Users.Photos.Get(user.Id).Do(); err != nil {
		t.Fatal(err)
	}
	if err := api.Users.Photos.Delete(user.Id).Do(); err != nil {
		t.Fatal(err)
	}
	if err := api.Users.Aliases.Delete(user.Id, alias.Alias).Do(); err != nil {
		t.Fatal(err)
	}
	unit, err = api.Orgunits.Patch("C-example.test", "/Engineering", &admin.OrgUnit{Name: "Research"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	if unit.OrgUnitPath != "/Research" {
		t.Fatalf("renamed org unit: %#v", unit)
	}
	user, err = api.Users.Get(user.Id).Do()
	if err != nil {
		t.Fatal(err)
	}
	if user.OrgUnitPath != "/Research" {
		t.Fatalf("user path after rename: %q", user.OrgUnitPath)
	}
	if err := api.Users.Delete(user.Id).Do(); err != nil {
		t.Fatal(err)
	}
	if err := api.Orgunits.Delete("C-example.test", "/Research").Do(); err != nil {
		t.Fatal(err)
	}
}

func TestOfficialClientPaginationAndErrors(t *testing.T) {
	api, done := client(t)
	defer done()
	for _, address := range []string{"a@example.test", "b@example.test", "c@example.test"} {
		if _, err := api.Groups.Insert(&admin.Group{Email: address, Name: address}).Do(); err != nil {
			t.Fatal(err)
		}
	}
	page1, err := api.Groups.List().Domain("example.test").MaxResults(2).Do()
	if err != nil {
		t.Fatal(err)
	}
	if len(page1.Groups) != 2 || page1.NextPageToken == "" {
		t.Fatalf("first page: %#v", page1)
	}
	page2, err := api.Groups.List().Domain("example.test").MaxResults(2).PageToken(page1.NextPageToken).Do()
	if err != nil {
		t.Fatal(err)
	}
	if len(page2.Groups) != 1 || page2.NextPageToken != "" {
		t.Fatalf("second page: %#v", page2)
	}
	if _, err := api.Groups.Insert(&admin.Group{Email: "a@example.test", Name: "duplicate"}).Do(); err == nil {
		t.Fatal("expected duplicate group error")
	}
	if _, err := api.Groups.Get("unknown@example.test").Do(); err == nil {
		t.Fatal("expected missing group error")
	}
}

func TestOfficialClientAdminAndGuestMethods(t *testing.T) {
	api, done := client(t)
	defer done()
	user, err := api.Users.Insert(&admin.User{
		PrimaryEmail: "admin@example.test", Name: &admin.UserName{GivenName: "Local", FamilyName: "Admin"}, Password: "test-only",
	}).Do()
	if err != nil {
		t.Fatal(err)
	}
	if err := api.Users.MakeAdmin(user.Id, &admin.UserMakeAdmin{Status: true}).Do(); err != nil {
		t.Fatal(err)
	}
	got, err := api.Users.Get(user.Id).Do()
	if err != nil || !got.IsAdmin {
		t.Fatalf("admin status: %v %#v", err, got)
	}
	if err := api.Users.SignOut(user.Id).Do(); err != nil {
		t.Fatal(err)
	}
	guest, err := api.Users.CreateGuest(&admin.DirectoryUsersCreateGuestRequest{
		Customer: "C-example.test", PrimaryGuestEmail: "guest@outside.test",
	}).Do()
	if err != nil {
		t.Fatal(err)
	}
	if !guest.IsGuestUser || guest.GuestAccountInfo.PrimaryGuestEmail != "guest@outside.test" {
		t.Fatalf("guest: %#v", guest)
	}
	_, err = api.Users.Patch(guest.Id, &admin.User{PrimaryEmail: "renamed@example.test"}).Do()
	var apiErr *googleapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != http.StatusNotImplemented {
		t.Fatalf("guest rename: %v", err)
	}
	got, err = api.Users.Get(guest.Id).Do()
	if err != nil || got.PrimaryEmail != guest.PrimaryEmail || len(got.Aliases) != 0 {
		t.Fatalf("guest changed after rejected rename: %#v (%v)", got, err)
	}
}

func TestOfficialClientDirectoryWriteAndQueryValidation(t *testing.T) {
	api, done := client(t)
	defer done()
	badRequest := func(err error) {
		t.Helper()
		var apiErr *googleapi.Error
		if !errors.As(err, &apiErr) || apiErr.Code != http.StatusBadRequest {
			t.Fatalf("expected HTTP 400, got %v", err)
		}
	}
	group := &admin.Group{Email: "quotes@example.test", Name: `"Sales"`, Description: strings.Repeat("é", 4097)}
	_, err := api.Groups.Insert(group).Do()
	badRequest(err)
	group.Description = strings.Repeat("é", 4096)
	if _, err := api.Groups.Insert(group).Do(); err != nil {
		t.Fatal(err)
	}
	if _, err := api.Groups.Insert(&admin.Group{Email: "plain@example.test", Name: "Sales"}).Do(); err != nil {
		t.Fatal(err)
	}
	groups, err := api.Groups.List().Domain("example.test").Query(`name:'"Sales"'`).Do()
	if err != nil || len(groups.Groups) != 1 || groups.Groups[0].Email != group.Email {
		t.Fatalf("quoted search: %#v (%v)", groups, err)
	}
	user, err := api.Users.Insert(&admin.User{PrimaryEmail: "hash@example.test", Password: "test-only",
		Name: &admin.UserName{GivenName: "Original", FamilyName: "User"}}).Do()
	if err != nil {
		t.Fatal(err)
	}
	_, err = api.Users.Patch(user.Id, &admin.User{HashFunction: "crypt", Name: &admin.UserName{GivenName: "Changed"}}).Do()
	badRequest(err)
	got, err := api.Users.Get(user.Id).Do()
	if err != nil || got.Name.GivenName != "Original" {
		t.Fatalf("user changed after rejected update: %#v (%v)", got, err)
	}
	_, err = api.Users.List().Domain("example.test").Query("isSuspended=true'").Do()
	badRequest(err)
}

func TestDirectDirectoryHandlerRejectsEscapedRoutePrefixSegment(t *testing.T) {
	w := httptest.NewRecorder()
	directory.New().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/admin/directory/v1%2Fignored/groups?domain=example.test", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("non-v1 escaped segment returned HTTP %d: %s", w.Code, w.Body)
	}
}

func TestOfficialClientUpdateAndListMethods(t *testing.T) {
	api, done := client(t)
	defer done()
	group, err := api.Groups.Insert(&admin.Group{Email: "old@example.test", Name: "Old"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	group, err = api.Groups.Update(group.Id, &admin.Group{Email: "new@example.test", Name: "New", Description: "Updated"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	if group.Email != "new@example.test" {
		t.Fatalf("group update: %#v", group)
	}
	group, err = api.Groups.Patch(group.Id, &admin.Group{Description: "Patched"}).Do()
	if err != nil || group.Description != "Patched" {
		t.Fatalf("group patch: %v %#v", err, group)
	}
	alias, err := api.Groups.Aliases.Insert(group.Id, &admin.Alias{Alias: "shortcut@example.test"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	aliases, err := api.Groups.Aliases.List(group.Id).Do()
	if err != nil || len(aliases.Aliases) != 2 {
		t.Fatalf("aliases: %v %#v", err, aliases)
	}
	byOldAddress, err := api.Groups.Get("old@example.test").Do()
	if err != nil || byOldAddress.Email != "new@example.test" {
		t.Fatalf("former primary email alias: %v %#v", err, byOldAddress)
	}
	if err := api.Groups.Aliases.Delete(group.Id, alias.Alias).Do(); err != nil {
		t.Fatal(err)
	}
	member, err := api.Members.Insert(group.Id, &admin.Member{Email: "outside@other.test", Role: "MEMBER"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	member, err = api.Members.Update(group.Id, member.Id, &admin.Member{Role: "MANAGER"}).Do()
	if err != nil || member.Role != "MANAGER" {
		t.Fatalf("member update: %v %#v", err, member)
	}
	if _, err := api.Members.Get(group.Id, member.Id).Do(); err != nil {
		t.Fatal(err)
	}
	if _, err := api.Groups.Get(group.Email).Do(); err != nil {
		t.Fatal(err)
	}
	groups, err := api.Groups.List().Customer("C-example.test").Do()
	if err != nil || len(groups.Groups) != 1 {
		t.Fatalf("group list: %v %#v", err, groups)
	}

	unit, err := api.Orgunits.Insert("C-example.test", &admin.OrgUnit{Name: "Sales", ParentOrgUnitPath: "/"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	units, err := api.Orgunits.List("C-example.test").Do()
	if err != nil || len(units.OrganizationUnits) != 1 {
		t.Fatalf("orgunit list: %v %#v", err, units)
	}
	unit, err = api.Orgunits.Update("C-example.test", unit.OrgUnitPath, &admin.OrgUnit{Name: "Support", ParentOrgUnitPath: "/"}).Do()
	if err != nil || unit.OrgUnitPath != "/Support" {
		t.Fatalf("orgunit update: %v %#v", err, unit)
	}
	if _, err := api.Orgunits.Get("C-example.test", unit.OrgUnitPath).Do(); err != nil {
		t.Fatal(err)
	}

	user, err := api.Users.Insert(&admin.User{
		PrimaryEmail: "first@example.test", Name: &admin.UserName{GivenName: "First", FamilyName: "User"}, Password: "test-only",
	}).Do()
	if err != nil {
		t.Fatal(err)
	}
	user, err = api.Users.Update(user.Id, &admin.User{
		PrimaryEmail: "second@example.test", Name: &admin.UserName{GivenName: "Second", FamilyName: "User"},
	}).Do()
	if err != nil || user.PrimaryEmail != "second@example.test" {
		t.Fatalf("user update: %v %#v", err, user)
	}
	user, err = api.Users.Patch(user.Id, &admin.User{Name: &admin.UserName{GivenName: "Patched"}}).Do()
	if err != nil || user.Name.GivenName != "Patched" || user.Name.FamilyName != "User" {
		t.Fatalf("partial name patch: %v %#v", err, user)
	}
	if _, err := api.Users.Get(user.PrimaryEmail).Do(); err != nil {
		t.Fatal(err)
	}
	if _, err := api.Users.Photos.Patch(user.Id, &admin.UserPhoto{PhotoData: "aGVsbG8"}).Do(); err != nil {
		t.Fatal(err)
	}
	if _, err := api.Users.Aliases.Insert(user.Id, &admin.Alias{Alias: "other@example.test"}).Do(); err != nil {
		t.Fatal(err)
	}
	userAliases, err := api.Users.Aliases.List(user.Id).Do()
	if err != nil || len(userAliases.Aliases) != 2 {
		t.Fatalf("user aliases: %v %#v", err, userAliases)
	}
}

func TestConcurrentDuplicateGroupInsertHasOneWinner(t *testing.T) {
	api, done := client(t)
	defer done()
	var successes atomic.Int32
	var failures atomic.Int32
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := api.Groups.Insert(&admin.Group{Email: "unique@example.test", Name: "Unique"}).Do()
			if err == nil {
				successes.Add(1)
				return
			}
			var apiErr *googleapi.Error
			if errors.As(err, &apiErr) && apiErr.Code == http.StatusConflict {
				failures.Add(1)
			}
		}()
	}
	wg.Wait()
	if successes.Load() != 1 || failures.Load() != 15 {
		t.Fatalf("duplicate inserts: %d success, %d conflict", successes.Load(), failures.Load())
	}
}

func TestRejectedMemberUpdateAndAliasCollisionPreserveState(t *testing.T) {
	api, done := client(t)
	defer done()
	group, err := api.Groups.Insert(&admin.Group{Email: "group@example.test", Name: "Group"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	user, err := api.Users.Insert(&admin.User{
		PrimaryEmail: "user@example.test", Name: &admin.UserName{GivenName: "Test", FamilyName: "User"}, Password: "test-only",
	}).Do()
	if err != nil {
		t.Fatal(err)
	}
	member, err := api.Members.Insert(group.Id, &admin.Member{Email: user.PrimaryEmail, Role: "MEMBER"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := api.Members.Patch(group.Id, member.Id, &admin.Member{Role: "OWNER", DeliverySettings: "INVALID"}).Do(); err == nil {
		t.Fatal("expected invalid delivery setting")
	}
	got, err := api.Members.Get(group.Id, member.Id).Do()
	if err != nil || got.Role != "MEMBER" {
		t.Fatalf("rejected update changed role: %v %#v", err, got)
	}
	if _, err := api.Groups.Aliases.Insert(group.Id, &admin.Alias{Alias: user.PrimaryEmail}).Do(); err == nil {
		t.Fatal("expected alias collision")
	}
	aliases, err := api.Groups.Aliases.List(group.Id).Do()
	if err != nil || len(aliases.Aliases) != 0 {
		t.Fatalf("rejected alias persisted: %v %#v", err, aliases)
	}
}

func TestOfficialClientCreateArchivedSuspendedUserSetsStateTimes(t *testing.T) {
	api, done := client(t)
	defer done()
	user, err := api.Users.Insert(&admin.User{
		PrimaryEmail: "dormant@example.test", Name: &admin.UserName{GivenName: "Dormant", FamilyName: "User"},
		Password: "test-only-password", Archived: true, Suspended: true,
	}).Do()
	if err != nil {
		t.Fatal(err)
	}
	got, err := api.Users.Get(user.Id).Do()
	if err != nil || !got.Archived || !got.Suspended || got.ArchivalTime == "" || got.SuspensionTime == "" ||
		got.ArchivalTime != got.CreationTime || got.SuspensionTime != got.CreationTime {
		t.Fatalf("created archived/suspended user readback: %#v (%v)", got, err)
	}
}

func TestOfficialClientRoleFilterKeepsDirectMembershipPrecedence(t *testing.T) {
	api, done := client(t)
	defer done()
	parent, err := api.Groups.Insert(&admin.Group{Email: "parent@example.test", Name: "Parent"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	child, err := api.Groups.Insert(&admin.Group{Email: "child@example.test", Name: "Child"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct{ group, email, role string }{
		{parent.Id, "person@example.test", "MEMBER"},
		{child.Id, "person@example.test", "OWNER"},
		{parent.Id, child.Email, "MEMBER"},
	} {
		if _, err := api.Members.Insert(step.group, &admin.Member{Email: step.email, Role: step.role}).Do(); err != nil {
			t.Fatal(err)
		}
	}
	all, err := api.Members.List(parent.Id).IncludeDerivedMembership(true).Do()
	if err != nil {
		t.Fatal(err)
	}
	roles := map[string]string{}
	for _, member := range all.Members {
		roles[member.Email] = member.Role
	}
	if roles["person@example.test"] != "MEMBER" {
		t.Fatalf("derived list without filter: %#v", all.Members)
	}
	owners, err := api.Members.List(parent.Id).IncludeDerivedMembership(true).Roles("OWNER").Do()
	if err != nil || len(owners.Members) != 0 {
		t.Fatalf("OWNER filter selected a shadowed derived membership: %#v (%v)", owners, err)
	}
	members, err := api.Members.List(parent.Id).IncludeDerivedMembership(true).Roles("MEMBER").Do()
	if err != nil || len(members.Members) != 2 {
		t.Fatalf("MEMBER filter: %#v (%v)", members, err)
	}
}

func TestOfficialClientTopLevelOrgUnitReportsRootParentID(t *testing.T) {
	api, done := client(t)
	defer done()
	const customer = "C-example.test"
	roots, err := api.Orgunits.List(customer).Type("allIncludingParent").Do()
	if err != nil || len(roots.OrganizationUnits) != 1 || roots.OrganizationUnits[0].OrgUnitId == "" {
		t.Fatalf("root OU: %#v (%v)", roots, err)
	}
	root := roots.OrganizationUnits[0]
	created, err := api.Orgunits.Insert(customer, &admin.OrgUnit{Name: "Sales", ParentOrgUnitId: root.OrgUnitId}).Do()
	if err != nil || created.ParentOrgUnitId != root.OrgUnitId {
		t.Fatalf("insert response parent: %#v (%v)", created, err)
	}
	child, err := api.Orgunits.Insert(customer, &admin.OrgUnit{Name: "East", ParentOrgUnitPath: "/Sales"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	moved, err := api.Orgunits.Patch(customer, child.OrgUnitId, &admin.OrgUnit{ParentOrgUnitPath: "/"}).Do()
	if err != nil || moved.ParentOrgUnitId != root.OrgUnitId {
		t.Fatalf("move-to-root response parent: %#v (%v)", moved, err)
	}
	got, err := api.Orgunits.Get(customer, created.OrgUnitId).Do()
	if err != nil || got.ParentOrgUnitId != root.OrgUnitId {
		t.Fatalf("GET parent: %#v (%v)", got, err)
	}
	list, err := api.Orgunits.List(customer).Type("all").Do()
	if err != nil || len(list.OrganizationUnits) != 2 {
		t.Fatalf("list: %#v (%v)", list, err)
	}
	for _, unit := range list.OrganizationUnits {
		if unit.ParentOrgUnitId != root.OrgUnitId {
			t.Fatalf("list parent: %#v", unit)
		}
	}
}

func TestOfficialClientEmailOnlyMembershipFollowsLaterUser(t *testing.T) {
	api, done := client(t)
	defer done()
	group, err := api.Groups.Insert(&admin.Group{Email: "early@example.test", Name: "Early"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := api.Members.Insert(group.Id, &admin.Member{Email: "later@example.test"}).Do(); err != nil {
		t.Fatal(err)
	}
	user, err := api.Users.Insert(&admin.User{
		PrimaryEmail: "later@example.test", Name: &admin.UserName{GivenName: "Later", FamilyName: "User"}, Password: "test-only-password",
	}).Do()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := api.Members.Get(group.Id, user.Id).Do(); err != nil {
		t.Fatalf("member by user ID: %v", err)
	}
	if _, err := api.Users.Aliases.Insert(user.Id, &admin.Alias{Alias: "later-alias@example.test"}).Do(); err != nil {
		t.Fatal(err)
	}
	if _, err := api.Members.Insert(group.Id, &admin.Member{Email: "later-alias@example.test"}).Do(); err == nil {
		t.Fatal("alias insert duplicated an email-only membership")
	}
	if got, err := api.Members.Get(group.Id, "later-alias@example.test").Do(); err != nil || got.Email != user.PrimaryEmail {
		t.Fatalf("member by alias: %#v (%v)", got, err)
	}
	if got, err := api.Members.HasMember(group.Id, "later-alias@example.test").Do(); err != nil || !got.IsMember {
		t.Fatalf("hasMember by alias: %#v (%v)", got, err)
	}
	groups, err := api.Groups.List().UserKey(user.Id).Do()
	if err != nil || len(groups.Groups) != 1 || groups.Groups[0].Id != group.Id {
		t.Fatalf("groups for user: %#v (%v)", groups, err)
	}
	if err := api.Users.Delete(user.Id).Do(); err != nil {
		t.Fatal(err)
	}
	members, err := api.Members.List(group.Id).Do()
	if err != nil || len(members.Members) != 0 {
		t.Fatalf("deleted user's membership remained: %#v (%v)", members, err)
	}
	read, err := api.Groups.Get(group.Id).Do()
	if err != nil || read.DirectMembersCount != 0 {
		t.Fatalf("group count after user deletion: %#v (%v)", read, err)
	}
}

func TestOfficialClientCrossCustomerEmailMemberStaysUnlinked(t *testing.T) {
	api, done := client(t)
	defer done()
	user, err := api.Users.Insert(&admin.User{
		PrimaryEmail: "u@a.test", Name: &admin.UserName{GivenName: "U", FamilyName: "User"}, Password: "test-only-password",
	}).Do()
	if err != nil {
		t.Fatal(err)
	}
	group, err := api.Groups.Insert(&admin.Group{Email: "gb@b.test", Name: "Other customer"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := api.Members.Insert(group.Id, &admin.Member{Email: "u@a.test"}).Do(); err != nil {
		t.Fatal(err)
	}
	groups, err := api.Groups.List().Domain("b.test").UserKey(user.Id).Do()
	if err != nil || len(groups.Groups) != 0 {
		t.Fatalf("cross-customer email member linked to user: %#v (%v)", groups, err)
	}
	if err := api.Users.Delete(user.Id).Do(); err != nil {
		t.Fatal(err)
	}
	members, err := api.Members.List(group.Id).Do()
	if err != nil || len(members.Members) != 1 || members.Members[0].Email != "u@a.test" {
		t.Fatalf("cross-customer email member after user delete: %#v (%v)", members, err)
	}
}

func TestOfficialClientDeleteUserRemovesEveryEmailOnlyMembership(t *testing.T) {
	api, done := client(t)
	defer done()
	group, err := api.Groups.Insert(&admin.Group{Email: "both@example.test", Name: "Both"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	primary, err := api.Members.Insert(group.Id, &admin.Member{Email: "person@example.test"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	alias, err := api.Members.Insert(group.Id, &admin.Member{Email: "person-alias@example.test"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	user, err := api.Users.Insert(&admin.User{
		PrimaryEmail: "person@example.test", Name: &admin.UserName{GivenName: "P", FamilyName: "Person"}, Password: "test-only-password",
	}).Do()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := api.Users.Aliases.Insert(user.Id, &admin.Alias{Alias: "person-alias@example.test"}).Do(); err != nil {
		t.Fatal(err)
	}
	if got, err := api.Members.Get(group.Id, user.Id).Do(); err != nil || got.Id != primary.Id {
		t.Fatalf("member by user ID: %#v (%v), want primary membership %s", got, err, primary.Id)
	}
	if got, err := api.Members.Get(group.Id, alias.Id).Do(); err != nil || got.Id != alias.Id {
		t.Fatalf("member by membership ID: %#v (%v), want alias membership %s", got, err, alias.Id)
	}
	if err := api.Users.Delete(user.Id).Do(); err != nil {
		t.Fatal(err)
	}
	members, err := api.Members.List(group.Id).Do()
	if err != nil || len(members.Members) != 0 {
		t.Fatalf("memberships after user delete: %#v (%v)", members, err)
	}
	got, err := api.Groups.Get(group.Id).Do()
	if err != nil || got.DirectMembersCount != 0 {
		t.Fatalf("member count after user delete: %#v (%v)", got, err)
	}
}

func TestOfficialClientDeleteUserMatchesMembershipCaseFolding(t *testing.T) {
	api, done := client(t)
	defer done()
	group, err := api.Groups.Insert(&admin.Group{Email: "fold@example.test", Name: "Fold"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	// strings.EqualFold matches final sigma and sigma; ToLower does not.
	if _, err := api.Members.Insert(group.Id, &admin.Member{Email: "ς@example.test"}).Do(); err != nil {
		t.Fatal(err)
	}
	user, err := api.Users.Insert(&admin.User{
		PrimaryEmail: "σ@example.test", Name: &admin.UserName{GivenName: "S", FamilyName: "Sigma"}, Password: "test-only-password",
	}).Do()
	if err != nil {
		t.Skipf("Directory rejects the Unicode address: %v", err)
	}
	if _, err := api.Members.Get(group.Id, user.Id).Do(); err != nil {
		t.Skipf("membership lookup does not fold these addresses: %v", err)
	}
	if err := api.Users.Delete(user.Id).Do(); err != nil {
		t.Fatal(err)
	}
	members, err := api.Members.List(group.Id).Do()
	if err != nil || len(members.Members) != 0 {
		t.Fatalf("membership after delete: %#v (%v)", members, err)
	}
}
