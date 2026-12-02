package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/misfitdev/floci-gws/internal/server"
	directory "google.golang.org/api/admin/directory/v1"
)

func TestOfficialGroupsSettingsRecordedLiveContracts(t *testing.T) {
	// The historical live fixtures use reply@example.test as an external
	// reserved-TLD address. Keep the local organization distinct so the
	// same request tests the same domain relationship.
	handler, err := server.HandlerForOrganization("parity.invalid")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(handler)
	defer srv.Close()
	read := func(path string) []map[string]any {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var rows []map[string]any
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			var row map[string]any
			if err := json.Unmarshal([]byte(line), &row); err != nil {
				t.Fatal(err)
			}
			rows = append(rows, row)
		}
		return rows
	}
	count := 0
	for _, suite := range []string{"core", "legacy", "methods", "interactions", "mail", "archive", "reply_validation", "identity", "invalid_enums", "invalid_booleans", "raw"} {
		t.Run(suite, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "local.jsonl")
			if err := run("local", srv.URL, "parity.invalid", path, suite); err != nil {
				t.Fatal(err)
			}
			suffix := "-" + strings.ReplaceAll(suite, "_", "-")
			if suite == "core" {
				suffix = ""
			}
			expected := read("../../docs/fixtures/group-settings" + suffix + "-live.jsonl")
			actual := read(path)
			if len(expected) != len(actual) {
				t.Fatalf("case counts: local=%d live=%d", len(actual), len(expected))
			}
			for i := range expected {
				if !reflect.DeepEqual(expected[i], actual[i]) {
					t.Errorf("%s\n live=%#v\nlocal=%#v", expected[i]["case"], expected[i], actual[i])
				}
			}
			count += len(actual)
		})
	}
	if count != 130 {
		t.Fatalf("expected 130 live cases, got %d", count)
	}
}

func TestCommittedCreateWithLostResponseIsCleanedUp(t *testing.T) {
	handler, err := server.HandlerForOrganization("example.test")
	if err != nil {
		t.Fatal(err)
	}
	var posts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/admin/directory/v1/groups" && posts.Add(1) == 1 {
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, r)
			if recorder.Code != http.StatusOK {
				t.Errorf("forwarded create returned %d", recorder.Code)
			}
			http.Error(w, "response lost", http.StatusBadGateway)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer srv.Close()
	err = run("local", srv.URL, "example.test", filepath.Join(t.TempDir(), "out.jsonl"), "core")
	if err == nil || !strings.Contains(err.Error(), "outcome unknown") {
		t.Fatalf("run error = %v, want ambiguous create failure", err)
	}
	response, err := http.Get(srv.URL + "/admin/directory/v1/groups?customer=my_customer")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("list groups returned HTTP %d", response.StatusCode)
	}
	var groups directory.Groups
	if err := json.NewDecoder(response.Body).Decode(&groups); err != nil {
		t.Fatal(err)
	}
	for _, group := range groups.Groups {
		if strings.HasPrefix(group.Email, "floci-gcp-settings-probe-") {
			t.Errorf("probe left %s behind", group.Email)
		}
	}
}

func TestArchiveTransitionProbeStartsFromArchivedGroup(t *testing.T) {
	handler, err := server.HandlerForOrganization("example.test")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(handler)
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "transition.jsonl")
	if err := run("local", srv.URL, "example.test", path, "archive_transition"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cases []caseResult
	for row := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
		var result caseResult
		if err := json.Unmarshal([]byte(row), &result); err != nil {
			t.Fatal(err)
		}
		cases = append(cases, result)
	}
	if len(cases) != 5 {
		t.Fatalf("wanted default state and four transition steps, got %d cases", len(cases))
	}
	for _, index := range []int{1, 3} {
		start := cases[index]
		if start.Status != 200 || start.Readback["archiveOnly"] != "true" || start.Readback["whoCanPostMessage"] != "NONE_CAN_POST" {
			t.Fatalf("archive setup at step %d: %+v", index, start)
		}
	}
}
