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

func TestOfficialDirectoryRecordedLiveContract(t *testing.T) {
	read := func(path string) []map[string]any {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var result []map[string]any
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			var item map[string]any
			if err := json.Unmarshal([]byte(line), &item); err != nil {
				t.Fatal(err)
			}
			// The live tenant has automatic secondary-domain aliases. This
			// emulator intentionally models one configured primary domain.
			if response, ok := item["response"].(map[string]any); ok {
				delete(response, "nonEditableAliases")
			}
			result = append(result, item)
		}
		return result
	}
	expected := read("../../docs/fixtures/directory-parity-live.jsonl")
	for _, mode := range []string{"memory", "sqlite"} {
		t.Run(mode, func(t *testing.T) {
			var srv *httptest.Server
			if mode == "memory" {
				handler, err := server.HandlerForOrganization("example.test")
				if err != nil {
					t.Fatal(err)
				}
				srv = httptest.NewServer(handler)
			} else {
				handler, closeStore, err := server.HandlerForOrganizationSQLite("example.test", filepath.Join(t.TempDir(), "state.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer closeStore()
				srv = httptest.NewServer(handler)
			}
			defer srv.Close()
			path := filepath.Join(t.TempDir(), "local.jsonl")
			if err := run("local", srv.URL, path); err != nil {
				t.Fatal(err)
			}
			actual := read(path)
			if len(actual) != len(expected) {
				t.Fatalf("case counts: actual=%d expected=%d", len(actual), len(expected))
			}
			for i := range expected {
				if !reflect.DeepEqual(expected[i], actual[i]) {
					t.Errorf("%s\n live=%#v\nlocal=%#v", expected[i]["case"], expected[i], actual[i])
				}
			}
		})
	}
}
