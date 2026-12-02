package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/misfitdev/floci-gws/internal/server"
	directory "google.golang.org/api/admin/directory/v1"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/groupssettings/v1"
	"google.golang.org/api/option"
)

func TestOfficialGroupsSettingsNormalizationSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.db")
	srv, closeServer := openPersistentTestServer(t, path, "example.test")
	defer func() { closeServer() }()
	dir, err := directory.NewService(t.Context(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	group, err := dir.Groups.Insert(&directory.Group{Email: "metadata@example.test", Name: "Metadata"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	setPermission := func(permission string) *groupssettings.Groups {
		t.Helper()
		api, err := groupssettings.NewService(t.Context(), option.WithEndpoint(srv.URL+"/groups/v1/groups/"), option.WithoutAuthentication())
		if err != nil {
			t.Fatal(err)
		}
		result, err := api.Groups.Patch(group.Email, &groupssettings.Groups{WhoCanAssistContent: permission}).Do()
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	if got := setPermission("ALL_MEMBERS").WhoCanMarkFavoriteReplyOnOwnTopic; got != "NONE" {
		t.Fatalf("first response permission = %q, want NONE", got)
	}
	setPermission("NONE")
	closeServer()
	srv, closeServer = openPersistentTestServer(t, path, "example.test")
	if got := setPermission("ALL_MEMBERS").WhoCanMarkFavoriteReplyOnOwnTopic; got != "ALL_MEMBERS" {
		t.Fatalf("response after restart = %q, want ALL_MEMBERS", got)
	}
}

func settingsClients(t *testing.T) (*directory.Service, *groupssettings.Service, func()) {
	t.Helper()
	srv := httptest.NewServer(server.Handler())
	dir, err := directory.NewService(context.Background(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		srv.Close()
		t.Fatal(err)
	}
	settings, err := groupssettings.NewService(context.Background(), option.WithEndpoint(srv.URL+"/groups/v1/groups/"), option.WithoutAuthentication())
	if err != nil {
		srv.Close()
		t.Fatal(err)
	}
	return dir, settings, srv.Close
}

func TestOfficialGroupsSettingsLifecycle(t *testing.T) {
	dir, settings, done := settingsClients(t)
	defer done()
	group, err := dir.Groups.Insert(&directory.Group{Email: "floci-gcp-config@example.test", Name: "floci-gcp-config", Description: "Original"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	got, err := settings.Groups.Get(group.Email).Do()
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != "groupsSettings#groups" || got.WhoCanDiscoverGroup != "ALL_IN_DOMAIN_CAN_DISCOVER" || got.WhoCanPostMessage != "ANYONE_CAN_POST" || got.EnableCollaborativeInbox != "false" {
		t.Fatalf("unexpected defaults: %#v", got)
	}
	patched, err := settings.Groups.Patch(group.Email, &groupssettings.Groups{
		WhoCanDiscoverGroup: "ANYONE_CAN_DISCOVER", WhoCanViewGroup: "ALL_MANAGERS_CAN_VIEW",
		WhoCanViewMembership: "ALL_MANAGERS_CAN_VIEW", IncludeInGlobalAddressList: "false",
		EnableCollaborativeInbox: "true", WhoCanAssistContent: "ALL_MEMBERS",
	}).Do()
	if err != nil {
		t.Fatal(err)
	}
	if patched.WhoCanAssignTopics != "ALL_MEMBERS" || patched.EnableCollaborativeInbox != "true" {
		t.Fatalf("collaborative inbox settings: %#v", patched)
	}
	// Live Groups Settings treats sparse PUT as a merge, preserving omitted fields.
	updated, err := settings.Groups.Update(group.Email, &groupssettings.Groups{WhoCanAssistContent: "OWNERS_AND_MANAGERS"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	if updated.WhoCanDiscoverGroup != "ANYONE_CAN_DISCOVER" || updated.WhoCanAssignTopics != "OWNERS_AND_MANAGERS" || updated.EnableCollaborativeInbox != "true" {
		t.Fatalf("sparse update or deprecated field mapping: %#v", updated)
	}
	updated, err = settings.Groups.Patch(group.Email, &groupssettings.Groups{WhoCanAssignTopics: "ALL_MEMBERS"}).Do()
	if err != nil || updated.WhoCanAssistContent != "OWNERS_AND_MANAGERS" || updated.WhoCanAssignTopics != "OWNERS_AND_MANAGERS" {
		t.Fatalf("deprecated assignment setting should be ignored: %v %#v", err, updated)
	}
	updated, err = settings.Groups.Update(group.Email, updated).Do()
	if err != nil || updated.WhoCanDiscoverGroup != "ANYONE_CAN_DISCOVER" || updated.EnableCollaborativeInbox != "true" {
		t.Fatalf("full GET resource update: %v %#v", err, updated)
	}
	updated, err = settings.Groups.Patch(group.Email, &groupssettings.Groups{CustomReplyTo: "admin@example.test", DefaultSender: "GROUP", FavoriteRepliesOnTop: "false"}).Do()
	if err != nil || updated.CustomReplyTo != "" || updated.DefaultSender != "" || updated.FavoriteRepliesOnTop != "true" {
		t.Fatalf("observed ignored mail settings: %v %#v", err, updated)
	}
	updated, err = settings.Groups.Patch(group.Email, &groupssettings.Groups{Name: "floci-gcp-renamed", Description: "Changed by Settings"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	directoryGroup, err := dir.Groups.Get(group.Id).Do()
	if err != nil || updated.Name != "floci-gcp-renamed" || directoryGroup.Name != updated.Name || directoryGroup.Description != updated.Description {
		t.Fatalf("settings and Directory identity diverged: %v %#v %#v", err, updated, directoryGroup)
	}
	alias := "floci-gcp-alias@example.test"
	if _, err := dir.Groups.Aliases.Insert(group.Id, &directory.Alias{Alias: alias}).Do(); err != nil {
		t.Fatal(err)
	}
	byAlias, err := settings.Groups.Get(alias).Do()
	if err != nil || byAlias.Email != group.Email {
		t.Fatalf("settings alias lookup: %v %#v", err, byAlias)
	}
	newEmail := "floci-gcp-new@example.test"
	if _, err := dir.Groups.Patch(group.Id, &directory.Group{Email: newEmail}).Do(); err != nil {
		t.Fatal(err)
	}
	byNewEmail, err := settings.Groups.Get(newEmail).Do()
	if err != nil || byNewEmail.Name != "floci-gcp-renamed" || byNewEmail.EnableCollaborativeInbox != "true" {
		t.Fatalf("settings after Directory email rename: %v %#v", err, byNewEmail)
	}
	byOldEmail, err := settings.Groups.Get(group.Email).Do()
	directoryGroup, directoryErr := dir.Groups.Get(group.Id).Do()
	if err != nil || directoryErr != nil || byOldEmail.Email != newEmail || !slices.Contains(directoryGroup.Aliases, group.Email) {
		t.Fatalf("old group email was not retained as an alias: %v %#v", err, byOldEmail)
	}
	_, err = settings.Groups.Get(group.Id).Do()
	assertSettingsError(t, err, 400, "invalid", "Missing/Invalid attribute value: id")
	other, err := dir.Groups.Insert(&directory.Group{Email: "floci-gcp-config@other.test", Name: "floci-gcp-other"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	otherSettings, err := settings.Groups.Get(other.Email).Do()
	if err != nil || otherSettings.WhoCanDiscoverGroup != "ALL_IN_DOMAIN_CAN_DISCOVER" {
		t.Fatalf("group/customer state leaked: %v %#v", err, otherSettings)
	}
	if err := dir.Groups.Delete(group.Id).Do(); err != nil {
		t.Fatal(err)
	}
	_, err = settings.Groups.Get(newEmail).Do()
	assertSettingsError(t, err, 404, "notFound", "A system error has occurred")
}

func TestOfficialGroupsSettingsConflicts(t *testing.T) {
	dir, settings, done := settingsClients(t)
	defer done()
	group, err := dir.Groups.Insert(&directory.Group{Email: "floci-gcp-conflicts@example.test", Name: "floci-gcp-conflicts"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	_, err = settings.Groups.Patch(group.Email, &groupssettings.Groups{WhoCanViewMembership: "ALL_MANAGERS_CAN_VIEW"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	_, err = settings.Groups.Patch(group.Email, &groupssettings.Groups{WhoCanModerateMembers: "ALL_MEMBERS"}).Do()
	assertSettingsError(t, err, 400, "badRequest", "Failed request validation in update settings: DONT_USE_OR_ELSE_WHO_CAN_MANAGE_MEMBERS_CANNOT_BE_BROADER_THAN_WHO_CAN_VIEW_MEMBERSHIP")
	gotAfterRejection, err := settings.Groups.Get(group.Email).Do()
	if err != nil || gotAfterRejection.WhoCanModerateMembers != "OWNERS_AND_MANAGERS" {
		t.Fatalf("rejected member permission changed settings: %v %#v", err, gotAfterRejection)
	}
	_, err = settings.Groups.Patch(group.Email, &groupssettings.Groups{WhoCanViewMembership: "ALL_MEMBERS_CAN_VIEW"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	_, err = settings.Groups.Patch(group.Email, &groupssettings.Groups{WhoCanPostMessage: "NONE_CAN_POST"}).Do()
	assertSettingsError(t, err, 400, "invalid", "Invalid attribute value: whoCanPostMessages=NONE_CAN_POST. To set PostPermissions to NONE_CAN_POST, please use enable ArchiveOnly mode.")
	_, err = settings.Groups.Patch(group.Email, &groupssettings.Groups{WhoCanJoin: "ANYONE_CAN_JOIN"}).Do()
	assertSettingsError(t, err, 400, "badRequest", "Failed request validation in update settings: GROUP_SETTINGS_WHO_CAN_JOIN_ALL_USERS_NOT_ALLOWED_IN_DOMAIN,GROUP_SETTINGS_WHO_CAN_JOIN_MODERATED_ALL_USERS_NOT_ALLOWED_IN_DOMAIN")
	got, err := settings.Groups.Patch(group.Email, &groupssettings.Groups{AllowExternalMembers: "true", WhoCanJoin: "ANYONE_CAN_JOIN"}).Do()
	if err != nil || got.WhoCanJoin != "ANYONE_CAN_JOIN" {
		t.Fatalf("external join setting: %v %#v", err, got)
	}
	got, err = settings.Groups.Patch(group.Email, &groupssettings.Groups{WhoCanDiscoverGroup: "ALL_MEMBERS_CAN_DISCOVER", WhoCanViewGroup: "ANYONE_CAN_VIEW"}).Do()
	if err != nil || got.WhoCanDiscoverGroup != "ALL_MEMBERS_CAN_DISCOVER" {
		t.Fatalf("discover/view distinction: %v %#v", err, got)
	}
	_, err = settings.Groups.Patch(group.Email, &groupssettings.Groups{WhoCanViewMembership: "ALL_IN_DOMAIN_CAN_VIEW"}).Do()
	assertSettingsError(t, err, 400, "badRequest", "Failed request validation in update settings: WHO_CAN_VIEW_MEMBERSHIP_CANNOT_BE_BROADER_THAN_WHO_CAN_SEE_GROUP")
	_, err = settings.Groups.Patch(group.Email, &groupssettings.Groups{Name: "floci-gcp-should-not-land", WhoCanDiscoverGroup: "INVALID_VISIBILITY"}).Do()
	assertSettingsError(t, err, 400, "invalid", "Invalid value for: INVALID_VISIBILITY is not a valid value")
	_, err = settings.Groups.Patch(group.Email, &groupssettings.Groups{MessageDisplayFont: "OTHER_FONT"}).Do()
	assertSettingsError(t, err, 400, "invalid", "Invalid value for: OTHER_FONT is not a valid value")
	_, err = settings.Groups.Patch(group.Email, &groupssettings.Groups{AllowWebPosting: "yes"}).Do()
	assertSettingsError(t, err, 400, "invalid", "Invalid value for: yes is not a valid value")
	got, err = settings.Groups.Get(group.Email).Do()
	if err != nil || got.Name != "floci-gcp-conflicts" || got.WhoCanViewMembership != "ALL_MEMBERS_CAN_VIEW" || got.WhoCanDiscoverGroup != "ALL_MEMBERS_CAN_DISCOVER" {
		t.Fatalf("failed writes mutated settings: %v %#v", err, got)
	}
	got, err = settings.Groups.Patch(group.Email, &groupssettings.Groups{ArchiveOnly: "true"}).Do()
	if err != nil || got.ArchiveOnly != "false" {
		t.Fatalf("observed archive-only behavior: %v %#v", err, got)
	}
	got, err = settings.Groups.Patch(group.Email, &groupssettings.Groups{ArchiveOnly: "true", WhoCanPostMessage: "NONE_CAN_POST"}).Do()
	if err != nil || got.ArchiveOnly != "true" || got.WhoCanPostMessage != "NONE_CAN_POST" {
		t.Fatalf("archive-only posting pair: %v %#v", err, got)
	}
	got, err = settings.Groups.Patch(group.Email, &groupssettings.Groups{ArchiveOnly: "false"}).Do()
	if err != nil || got.ArchiveOnly != "false" || got.WhoCanPostMessage != "ALL_MANAGERS_CAN_POST" {
		t.Fatalf("archive-only exit posting: %v %#v", err, got)
	}
}

func TestOfficialGroupsSettingsPermissionMappings(t *testing.T) {
	dir, settings, done := settingsClients(t)
	defer done()
	group, err := dir.Groups.Insert(&directory.Group{Email: "floci-gcp-permissions@example.test", Name: "floci-gcp-permissions"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	initial, err := settings.Groups.Get(group.Email).Do()
	if err != nil || initial.WhoCanMarkFavoriteReplyOnOwnTopic != "NONE" {
		t.Fatalf("fresh group legacy default: %v %#v", err, initial)
	}
	got, err := settings.Groups.Patch(group.Email, &groupssettings.Groups{WhoCanModerateMembers: "ALL_MEMBERS"}).Do()
	if err != nil || got.WhoCanModifyMembers != "ALL_MEMBERS" || got.WhoCanAdd != "ALL_MEMBERS_CAN_ADD" || got.WhoCanInvite != "ALL_MEMBERS_CAN_INVITE" || got.WhoCanApproveMembers != "ALL_MEMBERS_CAN_APPROVE" || got.WhoCanMarkFavoriteReplyOnOwnTopic != "NONE" {
		t.Fatalf("member permission mirrors: %v %#v", err, got)
	}
	got, err = settings.Groups.Get(group.Email).Do()
	if err != nil || got.WhoCanMarkFavoriteReplyOnOwnTopic != "OWNERS_AND_MANAGERS" {
		t.Fatalf("first-update legacy normalization: %v %#v", err, got)
	}
	got, err = settings.Groups.Patch(group.Email, &groupssettings.Groups{WhoCanModifyMembers: "OWNERS_ONLY"}).Do()
	if err != nil || got.WhoCanModerateMembers != "OWNERS_ONLY" || got.WhoCanAdd != "ALL_OWNERS_CAN_ADD" {
		t.Fatalf("legacy member permission write: %v %#v", err, got)
	}
	got, err = settings.Groups.Patch(group.Email, &groupssettings.Groups{WhoCanAdd: "ALL_MANAGERS_CAN_ADD"}).Do()
	if err != nil || got.WhoCanAdd != "ALL_OWNERS_CAN_ADD" {
		t.Fatalf("observed ignored legacy add setting: %v %#v", err, got)
	}
	got, err = settings.Groups.Patch(group.Email, &groupssettings.Groups{WhoCanApproveMembers: "ALL_MEMBERS_CAN_APPROVE"}).Do()
	if err != nil || got.WhoCanModerateMembers != "ALL_MEMBERS" || got.WhoCanModifyMembers != "ALL_MEMBERS" || got.WhoCanInvite != "ALL_MEMBERS_CAN_INVITE" {
		t.Fatalf("legacy approval permission write: %v %#v", err, got)
	}
	got, err = settings.Groups.Patch(group.Email, &groupssettings.Groups{WhoCanBanUsers: "OWNERS_ONLY", WhoCanInvite: "ALL_OWNERS_CAN_INVITE"}).Do()
	if err != nil || got.WhoCanBanUsers != "ALL_MEMBERS" || got.WhoCanInvite != "ALL_MEMBERS_CAN_INVITE" {
		t.Fatalf("observed ignored legacy permissions: %v %#v", err, got)
	}
	got, err = settings.Groups.Patch(group.Email, &groupssettings.Groups{WhoCanModerateContent: "ALL_MEMBERS"}).Do()
	if err != nil || got.WhoCanApproveMessages != "ALL_MEMBERS" || got.WhoCanDeleteAnyPost != "ALL_MEMBERS" || got.WhoCanMoveTopicsOut != "ALL_MEMBERS" {
		t.Fatalf("content permission mirrors: %v %#v", err, got)
	}
	got, err = settings.Groups.Patch(group.Email, &groupssettings.Groups{WhoCanAssistContent: "ALL_MEMBERS"}).Do()
	if err != nil || got.WhoCanAssignTopics != "ALL_MEMBERS" || got.WhoCanTakeTopics != "ALL_MEMBERS" || got.WhoCanMarkDuplicate != "ALL_MEMBERS" {
		t.Fatalf("metadata permission mirrors: %v %#v", err, got)
	}
	got, err = settings.Groups.Patch(group.Email, &groupssettings.Groups{WhoCanApproveMessages: "OWNERS_ONLY", WhoCanTakeTopics: "OWNERS_ONLY", ShowInGroupDirectory: "true"}).Do()
	if err != nil || got.WhoCanApproveMessages != "ALL_MEMBERS" || got.WhoCanTakeTopics != "ALL_MEMBERS" || got.ShowInGroupDirectory != "false" {
		t.Fatalf("observed ignored legacy fields: %v %#v", err, got)
	}
	got, err = settings.Groups.Patch(group.Email, &groupssettings.Groups{DefaultSender: "INVALID_ENUM"}).Do()
	if err != nil || got.DefaultSender != "" {
		t.Fatalf("ignored default sender enum: %v %#v", err, got)
	}
}

func TestOfficialGroupsSettingsObservedLengths(t *testing.T) {
	dir, settings, done := settingsClients(t)
	defer done()
	group, err := dir.Groups.Insert(&directory.Group{Email: "floci-gcp-lengths@example.test", Name: "floci-gcp-lengths"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	name := "floci-gcp-" + strings.Repeat("n", 70)
	description := strings.Repeat("d", 301)
	got, err := settings.Groups.Patch(group.Email, &groupssettings.Groups{Name: name, Description: description}).Do()
	if err != nil || got.Name != name || got.Description != description {
		t.Fatalf("live-accepted lengths: %v %#v", err, got)
	}
	_, err = settings.Groups.Patch(group.Email, &groupssettings.Groups{CustomFooterText: strings.Repeat("f", 1001)}).Do()
	assertSettingsError(t, err, 400, "invalid", "Invalid attribute value: customFooterText. Current customfooter text length is 1001. Max length is 1000")
}

func TestOfficialGroupsSettingsCustomReplyValidation(t *testing.T) {
	dir, settings, done := settingsClients(t)
	defer done()
	group, err := dir.Groups.Insert(&directory.Group{Email: "floci-gcp-replies@example.test", Name: "floci-gcp-replies"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{"invalid", "reply@other.test"} {
		_, err = settings.Groups.Patch(group.Email, &groupssettings.Groups{CustomReplyTo: invalid}).Do()
		assertSettingsError(t, err, 400, "invalid", "Invalid attribute value: customReplyTo ")
	}
	got, err := settings.Groups.Patch(group.Email, &groupssettings.Groups{ReplyTo: "REPLY_TO_CUSTOM", CustomReplyTo: group.Email}).Do()
	if err != nil || got.ReplyTo != "REPLY_TO_CUSTOM" || got.CustomReplyTo != "" {
		t.Fatalf("valid custom reply address: %v %#v", err, got)
	}
}

func assertSettingsError(t *testing.T, err error, status int, reason, message string) {
	t.Helper()
	var apiErr *googleapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != status || apiErr.Message != message || len(apiErr.Errors) != 1 || apiErr.Errors[0].Reason != reason {
		t.Fatalf("settings error = %v, want %d %s %q", err, status, reason, message)
	}
	if reason == "badRequest" {
		var body struct {
			Error struct {
				Status string `json:"status"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(apiErr.Body), &body); err != nil || body.Error.Status != "INVALID_ARGUMENT" {
			t.Fatalf("settings validation status: %s (%v)", apiErr.Body, err)
		}
	}
}

func TestSettingsUnknownFieldIgnoredLikeLiveAPI(t *testing.T) {
	srv := httptest.NewServer(server.Handler())
	defer srv.Close()
	dir, err := directory.NewService(context.Background(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	group, err := dir.Groups.Insert(&directory.Group{Email: "floci-gcp-raw@example.test", Name: "floci-gcp-raw"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPatch, srv.URL+"/groups/v1/groups/"+group.Email, strings.NewReader(`{"unsupportedSetting":"value"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("unknown field status = %d", resp.StatusCode)
	}
}

func TestSettingsDiscoveryOnlyExternalAddField(t *testing.T) {
	srv := httptest.NewServer(server.Handler())
	defer srv.Close()
	dir, err := directory.NewService(context.Background(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	settings, err := groupssettings.NewService(context.Background(), option.WithEndpoint(srv.URL+"/groups/v1/groups/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	group, err := dir.Groups.Insert(&directory.Group{Email: "floci-gcp-external-field@example.test", Name: "floci-gcp-external-field"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := settings.Groups.Patch(group.Email, &groupssettings.Groups{AllowExternalMembers: "true"}).Do(); err != nil {
		t.Fatal(err)
	}
	url := srv.URL + "/groups/v1/groups/" + group.Email
	req, err := http.NewRequest(http.MethodPatch, url, strings.NewReader(`{"whoCanAddExternalMembers":"END_USERS_CAN_ADD_EXTERNAL_MEMBERS"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var patched map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&patched); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || patched["whoCanAddExternalMembers"] != "END_USERS_CAN_ADD_EXTERNAL_MEMBERS" {
		t.Fatalf("patch response: %d %#v", resp.StatusCode, patched)
	}
	resp, err = srv.Client().Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var readback map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&readback); err != nil {
		t.Fatal(err)
	}
	if _, present := readback["whoCanAddExternalMembers"]; present {
		t.Fatalf("live GET omits discovery-only field: %#v", readback)
	}
}

func TestSettingsRejectsNonJSONResponseFormats(t *testing.T) {
	srv := httptest.NewServer(server.Handler())
	defer srv.Close()
	dir, err := directory.NewService(t.Context(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	group, err := dir.Groups.Insert(&directory.Group{Email: "format@example.test", Name: "Format"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	target := srv.URL + "/groups/v1/groups/" + group.Email
	for _, test := range []struct {
		method, query string
		code          int
	}{
		{http.MethodGet, "?alt=atom", http.StatusNotImplemented},
		{http.MethodGet, "?alt=xml", http.StatusBadRequest},
		{http.MethodPatch, "?alt=atom", http.StatusNotImplemented},
	} {
		req, err := http.NewRequest(test.method, target+test.query, strings.NewReader(`{"whoCanJoin":"INVITED_CAN_JOIN"}`))
		if err != nil {
			t.Fatal(err)
		}
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != test.code {
			t.Errorf("%s %s returned %d, want %d", test.method, test.query, res.StatusCode, test.code)
		}
	}
	settings, err := groupssettings.NewService(t.Context(), option.WithEndpoint(srv.URL+"/groups/v1/groups/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	got, err := settings.Groups.Get(group.Email).Do()
	if err != nil || got.WhoCanJoin == "INVITED_CAN_JOIN" {
		t.Fatalf("rejected response format changed state: %#v (%v)", got, err)
	}
}
