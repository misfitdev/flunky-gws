package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/misfitdev/floci-gws/internal/server"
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
