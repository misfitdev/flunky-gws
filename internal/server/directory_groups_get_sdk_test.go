package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/misfitdev/floci-gws/internal/server"
	directory "google.golang.org/api/admin/directory/v1"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
)

func TestOfficialDirectoryGroupsGetKeysAndErrors(t *testing.T) {
	handler, err := server.HandlerForOrganization("example.test")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(handler)
	defer srv.Close()
	dir, err := directory.NewService(context.Background(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	created, err := dir.Groups.Insert(&directory.Group{Name: "Walk", Email: "walk+x@example.test"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	// The generated client path-escapes "+" and "@" in groupKey.
	for _, key := range []string{created.Id, "walk+x@example.test", "WALK+X@example.test"} {
		got, err := dir.Groups.Get(key).Fields("email,id").Do()
		if err != nil {
			t.Fatalf("get %q: %v", key, err)
		}
		if got.Id != created.Id || got.Email != "walk+x@example.test" || got.Name != "" {
			t.Fatalf("get %q returned %+v", key, got)
		}
	}

	resp, err := http.Get(srv.URL + "/admin/%64irectory/v1/groups/" + created.Id + "?fields=email")
	if err != nil {
		t.Fatal(err)
	}
	var projected directory.Group
	decodeErr := json.NewDecoder(resp.Body).Decode(&projected)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || decodeErr != nil || projected.Email != created.Email || projected.Id != "" {
		t.Fatalf("masked escaped path: HTTP %d, group %+v, error %v", resp.StatusCode, projected, decodeErr)
	}

	_, err = dir.Groups.Get("missing@example.test").Do()
	var apiErr *googleapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != http.StatusNotFound || len(apiErr.Errors) != 1 || apiErr.Errors[0].Reason != "notFound" {
		t.Fatalf("missing group error = %#v", err)
	}
	_, err = dir.Groups.Get(created.Id).Fields("nosuch").Do()
	if !errors.As(err, &apiErr) || apiErr.Code != http.StatusBadRequest || len(apiErr.Errors) != 1 || apiErr.Errors[0].Reason != "invalidParameter" {
		t.Fatalf("invalid field mask error = %#v", err)
	}

	// The SDK cannot send a repeated fields parameter.
	resp, err = http.Get(srv.URL + "/admin/directory/v1/groups/" + created.Id + "?fields=email&fields=id")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), `"location":"fields"`) {
		t.Fatalf("repeated fields: %d %s", resp.StatusCode, body)
	}
}

func TestOfficialDirectoryUnmodeledMethodsReturnNotImplemented(t *testing.T) {
	handler, err := server.HandlerForOrganization("example.test")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(handler)
	defer srv.Close()
	dir, err := directory.NewService(context.Background(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	calls := map[string]func() error{
		"roles.list":   func() error { _, err := dir.Roles.List("my_customer").Do(); return err },
		"roles.get":    func() error { _, err := dir.Roles.Get("my_customer", "1").Do(); return err },
		"domains.list": func() error { _, err := dir.Domains.List("my_customer").Do(); return err },
		// A missing user must not turn an unmodeled subresource into a 404.
		"tokens.list missing user": func() error { _, err := dir.Tokens.List("nobody@example.test").Do(); return err },
		"asps.list missing user":   func() error { _, err := dir.Asps.List("nobody@example.test").Do(); return err },
	}
	for name, call := range calls {
		var apiErr *googleapi.Error
		if err := call(); !errors.As(err, &apiErr) || apiErr.Code != http.StatusNotImplemented || len(apiErr.Errors) != 1 || apiErr.Errors[0].Reason != "notImplemented" {
			t.Fatalf("%s error = %#v", name, err)
		}
	}
	resp, err := http.Get(srv.URL + "/admin/directory/v1/nosuchresource")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("undocumented route status = %d", resp.StatusCode)
	}
}

func TestOfficialDirectoryAndAdminServicesRejectNonJSONResponseFormats(t *testing.T) {
	handler, err := server.HandlerForOrganization("example.test")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(handler)
	defer srv.Close()
	for _, test := range []struct {
		method, path, body string
		code               int
	}{
		{http.MethodGet, "/admin/directory/v1/groups?domain=example.test&alt=json", "", http.StatusOK},
		{http.MethodGet, "/admin/directory/v1/groups?domain=example.test&alt=proto", "", http.StatusNotImplemented},
		{http.MethodPost, "/admin/directory/v1/groups?alt=media", `{"email":"alt@example.test","name":"Alt"}`, http.StatusNotImplemented},
		{http.MethodGet, "/admin/directory/v1/groups?domain=example.test&alt=bogus", "", http.StatusBadRequest},
		{http.MethodGet, "/admin/reports/v1/activity/users/all/applications/admin?alt=proto", "", http.StatusNotImplemented},
		{http.MethodGet, "/admin/datatransfer/v1/applications?alt=proto", "", http.StatusNotImplemented},
		{http.MethodGet, "/v1/groups:lookup?groupKey.id=alt@example.test&alt=proto", "", http.StatusNotImplemented},
		{http.MethodGet, "/admin/directory/v1/groups?domain=example.test&prettyPrint=true", "", http.StatusOK},
		{http.MethodGet, "/admin/directory/v1/groups?domain=example.test&prettyPrint=maybe", "", http.StatusBadRequest},
		{http.MethodPost, "/admin/directory/v1/groups?prettyPrint=yes", `{"email":"alt@example.test","name":"Alt"}`, http.StatusBadRequest},
		{http.MethodGet, "/v4/spreadsheets/none?prettyPrint=1", "", http.StatusBadRequest},
		{http.MethodGet, "/groups/v1/groups/alt@example.test?prettyPrint=", "", http.StatusBadRequest},
		{http.MethodPost, "/admin/directory/v1/groups?alt=%ZZ", `{"email":"alt@example.test","name":"Alt"}`, http.StatusBadRequest},
		{http.MethodPost, "/admin/datatransfer/v1/transfers?prettyPrint=%ZZ", `{}`, http.StatusBadRequest},
		{http.MethodGet, "/admin/directory/v1/groups?domain=example.test&unrelated=%ZZ", "", http.StatusOK},
		{http.MethodPost, "/admin/directory_v1/channels/stop?prettyPrint=maybe", `{"id":"c","resourceId":"r"}`, http.StatusBadRequest},
		{http.MethodPost, "/groups/v1/groups/alt@example.test?alt=atom", "", http.StatusNotFound},
		{http.MethodGet, "/admin/directory/v1/customer/my_customer/%72oles", "", http.StatusNotImplemented},
		{http.MethodGet, "/admin/directory/v1/customer/my_customer/%72oles?fields=noSuchField", "", http.StatusBadRequest},
		{http.MethodPost, "/admin/directory/v1/customer/my_customer/devices/chromeos/device%2F1%3AissueCommand", `{}`, http.StatusNotImplemented},
		{http.MethodGet, "/admin/reports/v1/activity/users/all/applications/admin?deviceFilter=&deviceFilter=x", "", http.StatusNotImplemented},
	} {
		req, err := http.NewRequest(test.method, srv.URL+test.path, strings.NewReader(test.body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != test.code {
			t.Errorf("%s %s = %d, want %d", test.method, test.path, res.StatusCode, test.code)
		}
	}
	dir, err := directory.NewService(context.Background(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dir.Groups.Get("alt@example.test").Do(); err == nil {
		t.Fatal("alt=media insert created a group")
	}
}

func TestOfficialDirectoryGroupInsertWithoutName(t *testing.T) {
	handler, err := server.HandlerForOrganization("example.test")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(handler)
	defer srv.Close()
	dir, err := directory.NewService(context.Background(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	_, err = dir.Groups.Insert(&directory.Group{Email: "unnamed@example.test"}).Do()
	var apiErr *googleapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != http.StatusNotImplemented {
		t.Fatalf("omitted name error = %v", err)
	}
	_, err = dir.Groups.Insert(&directory.Group{Email: "unnamed@example.test", ForceSendFields: []string{"Name"}}).Do()
	if !errors.As(err, &apiErr) || apiErr.Code != http.StatusBadRequest {
		t.Fatalf("empty name error = %v", err)
	}
	if _, err := dir.Groups.Get("unnamed@example.test").Do(); !errors.As(err, &apiErr) || apiErr.Code != http.StatusNotFound {
		t.Fatalf("rejected insert created a group: %v", err)
	}
}
