package server_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/misfitdev/floci-gws/internal/server"
	directory "google.golang.org/api/admin/directory/v1"
	reports "google.golang.org/api/admin/reports/v1"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/groupssettings/v1"
	"google.golang.org/api/option"
)

func TestOfficialReportsFilteredPagination(t *testing.T) {
	srv := httptest.NewServer(server.Handler())
	defer srv.Close()
	opts := []option.ClientOption{option.WithEndpoint(srv.URL + "/"), option.WithoutAuthentication()}
	dir, err := directory.NewService(t.Context(), opts...)
	if err != nil {
		t.Fatal(err)
	}
	api, err := reports.NewService(t.Context(), opts...)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"oldest", "middle", "newest"} {
		group, err := dir.Groups.Insert(&directory.Group{Email: name + "@example.test", Name: name}).Do()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := dir.Groups.Patch(group.Id, &directory.Group{Description: name}).Do(); err != nil {
			t.Fatal(err)
		}
	}
	token := ""
	for i, name := range []string{"newest", "middle", "oldest"} {
		page, err := api.Activities.List("all", "admin").EventName("CREATE_GROUP").MaxResults(1).PageToken(token).Do()
		if err != nil || len(page.Items) != 1 || len(page.Items[0].Events) != 1 {
			t.Fatalf("page %d: %#v (%v)", i, page, err)
		}
		found := false
		for _, parameter := range page.Items[0].Events[0].Parameters {
			found = found || parameter.Name == "GROUP_EMAIL" && parameter.Value == name+"@example.test"
		}
		if !found || (page.NextPageToken != "") != (i < 2) {
			t.Fatalf("page %d has unexpected fixture or token: %#v", i, page)
		}
		token = page.NextPageToken
	}
}

func TestOfficialReportsPageTokenStableAcrossNewActivity(t *testing.T) {
	srv, closeServer := openPersistentTestServer(t, filepath.Join(t.TempDir(), "reports.db"), "example.test")
	defer closeServer()
	opts := []option.ClientOption{option.WithEndpoint(srv.URL + "/"), option.WithoutAuthentication()}
	dir, err := directory.NewService(t.Context(), opts...)
	if err != nil {
		t.Fatal(err)
	}
	api, err := reports.NewService(t.Context(), opts...)
	if err != nil {
		t.Fatal(err)
	}
	create := func(name string) {
		t.Helper()
		if _, err := dir.Groups.Insert(&directory.Group{Email: name + "@example.test", Name: name}).Do(); err != nil {
			t.Fatal(err)
		}
	}
	groupEmail := func(activity *reports.Activity) string {
		for _, parameter := range activity.Events[0].Parameters {
			if parameter.Name == "GROUP_EMAIL" {
				return parameter.Value
			}
		}
		return ""
	}
	for _, name := range []string{"oldest", "middle", "newest"} {
		create(name)
	}
	var seen []string
	token := ""
	for page := 0; page < 10; page++ {
		result, err := api.Activities.List("all", "admin").EventName("CREATE_GROUP").MaxResults(1).PageToken(token).Do()
		if err != nil || len(result.Items) != 1 {
			t.Fatalf("page %d: %#v (%v)", page, result, err)
		}
		seen = append(seen, groupEmail(result.Items[0]))
		if result.NextPageToken == "" {
			break
		}
		token = result.NextPageToken
		if page == 0 {
			create("concurrent")
		}
	}
	want := []string{"newest@example.test", "middle@example.test", "oldest@example.test"}
	if !slices.Equal(seen, want) {
		t.Fatalf("pages = %v, want %v", seen, want)
	}
	_, err = api.Activities.List("all", "admin").PageToken("bm90LWEtc2VxdWVuY2U").Do()
	wantErrorCode(t, err, http.StatusBadRequest)
	// base64("2"): an offset token from an earlier emulator version.
	_, err = api.Activities.List("all", "admin").PageToken("Mg").Do()
	wantErrorCode(t, err, http.StatusBadRequest)
	// A well-formed cursor that names no activity in this history.
	_, err = api.Activities.List("all", "admin").PageToken(base64.RawURLEncoding.EncodeToString([]byte("after:999999:0"))).Do()
	wantErrorCode(t, err, http.StatusBadRequest)
	// After a reset rewinds the audit sequence, a token whose sequence is
	// reused by a different activity must not continue into the new history.
	first, err := api.Activities.List("all", "admin").EventName("CREATE_GROUP").MaxResults(1).Do()
	if err != nil || first.NextPageToken == "" {
		t.Fatalf("first page: %#v (%v)", first, err)
	}
	state := fixtureRequest(t, http.MethodGet, srv.URL+"/_floci/state", nil)
	state["activities"], state["auditSeq"], state["groups"], state["emails"] = []any{}, 0, map[string]any{}, map[string]any{}
	importState := func(snapshot map[string]any) {
		t.Helper()
		raw, _ := json.Marshal(snapshot)
		resp, err := http.Post(srv.URL+"/_floci/state?reset=true", "application/json", bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("reset import: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(resp.Body)
			t.Fatalf("reset import: %d %s", resp.StatusCode, body)
		}
	}
	importState(state)
	for _, name := range []string{"r1", "r2", "r3", "r4", "r5", "r6", "r7", "r8"} {
		create(name)
	}
	_, err = api.Activities.List("all", "admin").EventName("CREATE_GROUP").MaxResults(1).PageToken(first.NextPageToken).Do()
	wantErrorCode(t, err, http.StatusBadRequest)

	// A replacement that keeps the cursor activity's sequence and time but
	// changes its content is a different history too.
	second, err := api.Activities.List("all", "admin").EventName("CREATE_GROUP").MaxResults(1).Do()
	if err != nil || second.NextPageToken == "" {
		t.Fatalf("page before forged import: %#v (%v)", second, err)
	}
	state = fixtureRequest(t, http.MethodGet, srv.URL+"/_floci/state", nil)
	activities := state["activities"].([]any)
	newest := activities[len(activities)-1].(map[string]any)["data"].(map[string]any)
	newest["ipAddress"] = "203.0.113.9"
	importState(state)
	_, err = api.Activities.List("all", "admin").EventName("CREATE_GROUP").MaxResults(1).PageToken(second.NextPageToken).Do()
	wantErrorCode(t, err, http.StatusBadRequest)
	_, err = api.Activities.List("all", "admin").DeviceFilter(`deviceType="ANDROID"`).Do()
	wantErrorCode(t, err, http.StatusNotImplemented)
	_, err = api.Activities.List("all", "admin").AgentInfoFilter(`agentId="agent"`).Do()
	wantErrorCode(t, err, http.StatusNotImplemented)
}

func noticeServer(t *testing.T) (*httptest.Server, <-chan http.Header) {
	t.Helper()
	notices := make(chan http.Header, 32)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case notices <- r.Header.Clone():
		default:
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	return srv, notices
}

func nextNotice(t *testing.T, notices <-chan http.Header, state string) http.Header {
	t.Helper()
	select {
	case got := <-notices:
		if got.Get("X-Goog-Resource-State") != state || got.Get("X-Goog-Channel-ID") == "" || got.Get("X-Goog-Resource-ID") == "" || got.Get("X-Goog-Message-Number") == "" {
			t.Fatalf("notice headers = %#v; want %s", got, state)
		}
		return got
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for %s notice", state)
		return nil
	}
}

func noNotice(t *testing.T, notices <-chan http.Header) {
	t.Helper()
	select {
	case got := <-notices:
		t.Fatalf("unexpected notice: %#v", got)
	case <-time.After(250 * time.Millisecond):
	}
}

func TestOfficialReportsActivitiesWatchAndStop(t *testing.T) {
	srv := httptest.NewServer(server.Handler())
	defer srv.Close()
	callback, notices := noticeServer(t)
	defer callback.Close()
	ctx := context.Background()
	dir, err := directory.NewService(ctx, option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	rep, err := reports.NewService(ctx, option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	watch, err := rep.Activities.Watch("all", "admin", &reports.Channel{Id: "reports-1", Address: callback.URL, Type: "web_hook", Token: "local-token"}).EventName("CREATE_GROUP").Do()
	if err != nil || watch.ResourceId == "" || watch.Expiration == 0 {
		t.Fatalf("Reports watch = %#v, %v", watch, err)
	}
	if got := nextNotice(t, notices, "sync"); got.Get("X-Goog-Channel-Token") != "local-token" {
		t.Fatalf("sync token = %#v", got)
	}
	group, err := dir.Groups.Insert(&directory.Group{Email: "floci-gcp-report@example.test", Name: "floci-gcp-report"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	if got := nextNotice(t, notices, "CREATE_GROUP"); got.Get("X-Goog-Message-Number") != "2" {
		t.Fatalf("event sequence = %#v", got)
	}
	items, err := rep.Activities.List("all", "admin").EventName("CREATE_GROUP").Do()
	if err != nil || len(items.Items) != 1 || items.Items[0].Events[0].Name != "CREATE_GROUP" || items.Items[0].Id.ApplicationName != "admin" {
		t.Fatalf("Reports list = %#v, %v", items, err)
	}
	if _, err := rep.Activities.List("all", "drive").Do(); err == nil {
		t.Fatal("unsupported Reports application returned admin events")
	}
	if _, err := dir.Groups.Patch(group.Id, &directory.Group{Name: "floci-gcp-renamed"}).Do(); err != nil {
		t.Fatal(err)
	}
	noNotice(t, notices) // eventName filter excludes CHANGE_GROUP_NAME
	if err := rep.Channels.Stop(watch).Do(); err != nil {
		t.Fatal(err)
	}
	if _, err := dir.Groups.Insert(&directory.Group{Email: "floci-gcp-second@example.test", Name: "floci-gcp-second"}).Do(); err != nil {
		t.Fatal(err)
	}
	noNotice(t, notices)
}

func TestOfficialDirectoryUserAndAliasWatches(t *testing.T) {
	srv := httptest.NewServer(server.Handler())
	defer srv.Close()
	callback, notices := noticeServer(t)
	defer callback.Close()
	dir, err := directory.NewService(context.Background(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	usersWatch, err := dir.Users.Watch(&directory.Channel{Id: "users-1", Address: callback.URL, Type: "web_hook", Token: "users-token"}).Event("add").Domain("example.test").Do()
	if err != nil {
		t.Fatal(err)
	}
	nextNotice(t, notices, "sync")
	user, err := dir.Users.Insert(&directory.User{Password: "test-only-password", PrimaryEmail: "watch@example.test", Name: &directory.UserName{GivenName: "Watch", FamilyName: "User"}}).Do()
	if err != nil {
		t.Fatal(err)
	}
	if got := nextNotice(t, notices, "add"); got.Get("X-Goog-Channel-ID") != usersWatch.Id {
		t.Fatalf("user notice = %#v", got)
	}
	aliasWatch, err := dir.Users.Aliases.Watch(user.Id, &directory.Channel{Id: "aliases-1", Address: callback.URL, Type: "web_hook", Token: "alias-token"}).Event("add").Do()
	if err != nil {
		t.Fatal(err)
	}
	nextNotice(t, notices, "sync")
	if _, err := dir.Users.Aliases.Insert(user.Id, &directory.Alias{Alias: "watch-alias@example.test"}).Do(); err != nil {
		t.Fatal(err)
	}
	if got := nextNotice(t, notices, "add"); got.Get("X-Goog-Channel-ID") != aliasWatch.Id {
		t.Fatalf("alias notice = %#v", got)
	}
	if err := dir.Channels.Stop(aliasWatch).Do(); err != nil {
		t.Fatal(err)
	}
	if _, err := dir.Users.Aliases.Insert(user.Id, &directory.Alias{Alias: "watch-alias2@example.test"}).Do(); err != nil {
		t.Fatal(err)
	}
	noNotice(t, notices)
	if err := dir.Channels.Stop(usersWatch).Do(); err != nil {
		t.Fatal(err)
	}
	updateWatch, err := dir.Users.Watch(&directory.Channel{Id: "users-update", Address: callback.URL, Type: "web_hook"}).Event("update").Do()
	if err != nil {
		t.Fatal(err)
	}
	nextNotice(t, notices, "sync")
	if _, err := dir.Users.Patch(user.Id, &directory.User{RecoveryEmail: "recovery@example.test"}).Do(); err != nil {
		t.Fatal(err)
	}
	if got := nextNotice(t, notices, "update"); got.Get("X-Goog-Channel-ID") != updateWatch.Id {
		t.Fatalf("user update notice = %#v", got)
	}
	rep, err := reports.NewService(context.Background(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	activities, err := rep.Activities.List("all", "admin").EventName("UPDATE_USER").Do()
	if err != nil || len(activities.Items) != 0 {
		t.Fatalf("invented UPDATE_USER activity = %#v, %v", activities, err)
	}
}

func TestReportsFailedMutationExpiryAndRetry(t *testing.T) {
	srv := httptest.NewServer(server.Handler())
	defer srv.Close()
	var attempts atomic.Int32
	notices := make(chan http.Header, 32)
	callback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		notices <- r.Header.Clone()
		if r.Header.Get("X-Goog-Resource-State") == "CREATE_GROUP" && attempts.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer callback.Close()
	ctx := context.Background()
	dir, _ := directory.NewService(ctx, option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	rep, _ := reports.NewService(ctx, option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	watch, err := rep.Activities.Watch("all", "admin", &reports.Channel{Id: "retry-1", Address: callback.URL, Type: "web_hook", Expiration: time.Now().Add(time.Second).UnixMilli()}).EventName("CREATE_GROUP").Do()
	if err != nil {
		t.Fatal(err)
	}
	nextNotice(t, notices, "sync")
	if _, err := dir.Groups.Insert(&directory.Group{Email: "bad@example.test", Name: ""}).Do(); err == nil {
		t.Fatal("invalid group creation succeeded")
	}
	noNotice(t, notices)
	if _, err := dir.Groups.Insert(&directory.Group{Email: "floci-gcp-retry@example.test", Name: "floci-gcp-retry"}).Do(); err != nil {
		t.Fatal(err)
	}
	first := nextNotice(t, notices, "CREATE_GROUP")
	second := nextNotice(t, notices, "CREATE_GROUP")
	if first.Get("X-Goog-Message-Number") != second.Get("X-Goog-Message-Number") {
		t.Fatalf("retry changed message number: %q %q", first.Get("X-Goog-Message-Number"), second.Get("X-Goog-Message-Number"))
	}
	time.Sleep(time.Until(time.UnixMilli(watch.Expiration)) + 20*time.Millisecond)
	if _, err := dir.Groups.Insert(&directory.Group{Email: "floci-gcp-after-expiry@example.test", Name: "floci-gcp-after-expiry"}).Do(); err != nil {
		t.Fatal(err)
	}
	noNotice(t, notices)
	activities, err := rep.Activities.List("all", "admin").EventName("CREATE_GROUP").Do()
	if err != nil || len(activities.Items) != 2 || !strings.HasPrefix(activities.Items[0].Events[0].Name, "CREATE_") {
		t.Fatalf("activities after expiry = %#v, %v", activities, err)
	}
}

func TestOfficialReportsGroupEventNamesAndResourceFilters(t *testing.T) {
	srv := httptest.NewServer(server.Handler())
	defer srv.Close()
	callback, notices := noticeServer(t)
	defer callback.Close()
	ctx := context.Background()
	dir, err := directory.NewService(ctx, option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	rep, err := reports.NewService(ctx, option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	first, err := dir.Groups.Insert(&directory.Group{Email: "floci-gcp-first@example.test", Name: "floci-gcp-first"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	second, err := dir.Groups.Insert(&directory.Group{Email: "floci-gcp-other@example.test", Name: "floci-gcp-other"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	watch, err := rep.Activities.Watch("all", "admin", &reports.Channel{Id: "resource-filter", Address: callback.URL, Type: "web_hook"}).Filters("GROUP_EMAIL==floci-gcp-first-new@example.test").Do()
	if err != nil {
		t.Fatal(err)
	}
	nextNotice(t, notices, "sync")
	if _, err := dir.Groups.Patch(second.Id, &directory.Group{Name: "floci-gcp-other-renamed"}).Do(); err != nil {
		t.Fatal(err)
	}
	noNotice(t, notices)
	if _, err := dir.Groups.Patch(first.Id, &directory.Group{Name: "floci-gcp-first-renamed", Description: "changed", Email: "floci-gcp-first-new@example.test"}).Do(); err != nil {
		t.Fatal(err)
	}
	for _, event := range []string{"CHANGE_GROUP_EMAIL", "CHANGE_GROUP_NAME", "CHANGE_GROUP_DESCRIPTION"} {
		if got := nextNotice(t, notices, event); got.Get("X-Goog-Channel-ID") != watch.Id {
			t.Fatalf("wrong channel: %#v", got)
		}
	}
	for _, name := range []string{"CHANGE_GROUP_NAME", "CHANGE_GROUP_EMAIL", "CHANGE_GROUP_DESCRIPTION"} {
		items, err := rep.Activities.List("all", "admin").EventName(name).Filters("GROUP_EMAIL==floci-gcp-first-new@example.test").Do()
		if err != nil || len(items.Items) != 1 || items.Items[0].Events[0].Name != name {
			t.Fatalf("%s activity = %#v, %v", name, items, err)
		}
		if items.Items[0].Events[0].Type != "GROUP_SETTINGS" || items.Items[0].Actor.CallerType != "USER" || items.Items[0].Events[0].Parameters[0].Name != "GROUP_EMAIL" {
			t.Fatalf("%s live-observed shape = %#v", name, items.Items[0])
		}
	}
	items, err := rep.Activities.List("all", "admin").Filters("GROUP_EMAIL==" + second.Email).EventName("CHANGE_GROUP_NAME").Do()
	if err != nil || len(items.Items) != 1 {
		t.Fatalf("second group filter = %#v, %v", items, err)
	}
	items, err = rep.Activities.List("all", "admin").CustomerId("C-other.test").Do()
	if err != nil || len(items.Items) != 0 {
		t.Fatalf("other customer filter = %#v, %v", items, err)
	}
}

func TestOfficialReportsMemberSettingsAndUserLifecycle(t *testing.T) {
	srv := httptest.NewServer(server.Handler())
	defer srv.Close()
	ctx := context.Background()
	dir, err := directory.NewService(ctx, option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	rep, err := reports.NewService(ctx, option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	settings, err := groupssettings.NewService(ctx, option.WithEndpoint(srv.URL+"/groups/v1/groups/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	group, err := dir.Groups.Insert(&directory.Group{Email: "floci-gcp-coverage@example.test", Name: "floci-gcp-coverage"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	member, err := dir.Members.Insert(group.Id, &directory.Member{Email: "outside@other.test", Role: "MEMBER"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dir.Members.Patch(group.Id, member.Id, &directory.Member{Role: "OWNER"}).Do(); err != nil {
		t.Fatal(err)
	}
	if _, err := dir.Members.Patch(group.Id, member.Id, &directory.Member{Role: "INVALID"}).Do(); err == nil {
		t.Fatal("invalid role update succeeded")
	}
	if err := dir.Members.Delete(group.Id, member.Id).Do(); err != nil {
		t.Fatal(err)
	}
	if _, err := settings.Groups.Patch(group.Email, &groupssettings.Groups{EnableCollaborativeInbox: "true"}).Do(); err != nil {
		t.Fatal(err)
	}
	user, err := dir.Users.Insert(&directory.User{Password: "test-only-password", PrimaryEmail: "lifecycle@example.test", Name: &directory.UserName{GivenName: "Life", FamilyName: "Cycle"}}).Do()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dir.Users.Patch(user.Id, &directory.User{Archived: true}).Do(); err != nil {
		t.Fatal(err)
	}
	if _, err := dir.Users.Patch(user.Id, &directory.User{Suspended: true}).Do(); err != nil {
		t.Fatal(err)
	}
	if err := dir.Users.Delete(user.Id).Do(); err != nil {
		t.Fatal(err)
	}
	if err := dir.Users.Undelete(user.Id, &directory.UserUndelete{OrgUnitPath: "/"}).Do(); err != nil {
		t.Fatal(err)
	}
	if err := dir.Groups.Delete(group.Id).Do(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"CREATE_GROUP", "ADD_GROUP_MEMBER", "UPDATE_GROUP_MEMBER", "REMOVE_GROUP_MEMBER", "CHANGE_GROUP_SETTING", "CREATE_USER", "ARCHIVE_USER", "SUSPEND_USER", "DELETE_USER", "UNDELETE_USER", "DELETE_GROUP"} {
		items, err := rep.Activities.List("all", "admin").EventName(name).Do()
		if err != nil || len(items.Items) != 1 || items.Items[0].Events[0].Name != name {
			t.Fatalf("%s activity = %#v, %v", name, items, err)
		}
	}
}

func TestOfficialReportsRejectsUnsupportedWatchFiltersAndHTTPDestinations(t *testing.T) {
	srv := httptest.NewServer(server.Handler())
	defer srv.Close()
	rep, err := reports.NewService(context.Background(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	channel := &reports.Channel{Id: "invalid-filter", Address: "http://127.0.0.1:12345/hook", Type: "web_hook"}
	if _, err := rep.Activities.Watch("all", "admin", channel).GroupIdFilter("id:group").Do(); err == nil {
		t.Fatal("actor-membership group filter was treated as target-resource filtering")
	} else {
		wantErrorCode(t, err, 501)
	}
	if _, err := rep.Activities.Watch("all", "admin", channel).Filters("RESOURCE_ID==group").Do(); err == nil {
		t.Fatal("unmodeled RESOURCE_ID filter was accepted")
	} else {
		wantErrorCode(t, err, 501)
	}
	if _, err := rep.Activities.List("all", "admin").StartTime(time.Now().Add(time.Hour).UTC().Format(time.RFC3339)).Do(); err == nil {
		t.Fatal("future startTime was accepted")
	} else {
		wantErrorCode(t, err, 400)
	}
	if _, err := rep.Activities.Watch("all", "admin", channel).StartTime(time.Now().UTC().Format(time.RFC3339)).Do(); err == nil {
		t.Fatal("unsupported watch filter was accepted")
	} else if apiErr, ok := err.(*googleapi.Error); !ok || apiErr.Code != http.StatusNotImplemented {
		t.Fatalf("unsupported filter error = %v", err)
	}
	channel = &reports.Channel{Id: "invalid-address", Address: "http://internal.example/hook", Type: "web_hook"}
	if _, err := rep.Activities.Watch("all", "admin", channel).Do(); err == nil {
		t.Fatal("unlisted HTTP callback host was accepted")
	} else if apiErr, ok := err.(*googleapi.Error); !ok || apiErr.Code != http.StatusBadRequest {
		t.Fatalf("invalid callback error = %v", err)
	}
}
