package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/misfitdev/floci-gws/internal/server"
	ci "google.golang.org/api/cloudidentity/v1"
	"google.golang.org/api/option"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestLiveMutationGuard(t *testing.T) {
	for _, test := range []struct {
		name, method, path, body string
		allowed                  bool
	}{
		{"unrelated create", "POST", "groups", `{"displayName":"existing","groupKey":{"id":"existing@example.test"}}`, false},
		{"unrelated patch", "PATCH", "groups/existing", `{"description":"change"}`, false},
		{"unrelated delete", "DELETE", "groups/existing", "", false},
		{"remove fixture prefix", "PATCH", "groups/fixture", `{"displayName":"unprefixed"}`, false},
		{"non-object patch", "PATCH", "groups/fixture", `[]`, false},
		{"null display name", "PATCH", "groups/fixture", `{"displayName":null}`, false},
		{"masked name clear", "PATCH", "groups/fixture?updateMask=display_name", `{}`, false},
		{"different customer", "POST", "groups", `{"parent":"customers/other","displayName":"floci-gcp-test-UNIQUE-new","groupKey":{"id":"floci-gcp-test-UNIQUE-new@example.test"}}`, false},
		{"fixture creation", "POST", "groups", `{"parent":"customers/C-test","displayName":"floci-gcp-test-UNIQUE-new","groupKey":{"id":"floci-gcp-test-UNIQUE-new@example.test"}}`, true},
		{"unrelated member", "POST", "groups/fixture/memberships", `{"preferredMemberKey":{"id":"existing@example.test"}}`, false},
		{"fixture metadata", "PATCH", "groups/fixture", `{"description":"change"}`, true},
		{"fixture cleanup", "DELETE", "groups/fixture", "", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			c := &capture{config: configuration{mode: "live", domain: "example.test", customer: "C-test", prefix: "floci-gcp-test-UNIQUE"}, allowed: map[string]string{"groups/fixture": "floci-gcp-test-UNIQUE-parent@example.test"}, base: transportFunc(func(*http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
			})}
			r, err := http.NewRequest(test.method, "https://cloudidentity.googleapis.com/v1/"+test.path, strings.NewReader(test.body))
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.RoundTrip(r)
			if test.allowed {
				if err != nil || calls != 1 {
					t.Fatalf("authorized fixture operation: calls=%d err=%v", calls, err)
				}
			} else if err == nil || calls != 0 {
				t.Fatalf("unrelated mutation reached transport: calls=%d err=%v", calls, err)
			}
		})
	}
}

func TestLiveProbeRejectsForeignEndpoint(t *testing.T) {
	c := &capture{config: configuration{mode: "live"}, base: transportFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("foreign endpoint reached authenticated transport")
		return nil, nil
	})}
	r, err := http.NewRequest(http.MethodGet, "https://example.test/v1/groups:lookup", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.RoundTrip(r); err == nil {
		t.Fatal("foreign endpoint accepted")
	}
}

func TestLiveCreateTracksFixtureWhenOutcomeUnknown(t *testing.T) {
	for _, test := range []struct {
		name, body string
		status     int
		tracked    bool
		ok         bool
	}{
		{"lost response", `upstream reset`, http.StatusBadGateway, true, false},
		{"pending operation", `{"done":false}`, http.StatusOK, true, false},
		{"conflict", `{"error":{"code":409,"message":"exists"}}`, http.StatusConflict, false, false},
		{"terminal rejection", `{"done":true,"error":{"code":3,"message":"invalid"}}`, http.StatusOK, false, false},
		{"terminal deadline exceeded", `{"done":true,"error":{"code":4,"message":"deadline"}}`, http.StatusOK, true, false},
		{"created", `{"done":true,"response":{}}`, http.StatusOK, true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1/groups" {
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(test.status)
				io.WriteString(w, test.body)
			}))
			defer srv.Close()
			api, err := ci.NewService(t.Context(), option.WithoutAuthentication(), option.WithEndpoint(srv.URL+"/"))
			if err != nil {
				t.Fatal(err)
			}
			c := configuration{customer: "C-test", prefix: "floci-gcp-test-UNIQUE"}
			email := "floci-gcp-test-UNIQUE-parent@example.test"
			tracked, err := createLive(t.Context(), api, c, "parent", email)
			if (tracked != nil) != test.tracked || (err == nil) != test.ok {
				t.Fatalf("tracked=%v err=%v", tracked, err)
			}
			if tracked != nil && (tracked.GroupKey == nil || tracked.GroupKey.Id != email || tracked.Name != "") {
				t.Fatalf("tracked fixture %+v does not resolve by the requested email", tracked)
			}
		})
	}
}

func TestOfficialCloudIdentityRecordedLiveContracts(t *testing.T) {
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
	expected := read("../../docs/fixtures/cloud-identity-live.jsonl")
	if len(expected) != 39 {
		t.Fatalf("expected 39 recorded live cases, got %d", len(expected))
	}
	for _, row := range expected {
		if code, ok := row["status"].(float64); !ok || code < 200 || code > 599 {
			t.Fatalf("invalid recorded status: %v", row["case"])
		}
	}
	for _, mode := range []string{"memory", "sqlite"} {
		t.Run(mode, func(t *testing.T) {
			var srv *httptest.Server
			if mode == "memory" {
				h, err := server.HandlerForOrganization("example.test")
				if err != nil {
					t.Fatal(err)
				}
				srv = httptest.NewServer(h)
			} else {
				h, closeStore, err := server.HandlerForOrganizationSQLite("example.test", filepath.Join(t.TempDir(), "state.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer closeStore()
				srv = httptest.NewServer(h)
			}
			defer srv.Close()
			path := filepath.Join(t.TempDir(), "local.jsonl")
			if err := run(configuration{mode: "local", endpoint: srv.URL + "/", domain: "example.test", output: path}); err != nil {
				t.Fatal(err)
			}
			actual := read(path)
			if len(actual) != len(expected) {
				t.Fatalf("case counts: local=%d live=%d", len(actual), len(expected))
			}
			for i, want := range expected {
				if actual[i]["case"] != want["case"] {
					t.Fatalf("case order differs: local=%v live=%v", actual[i]["case"], want["case"])
				}
				if want["case"] == "membership.reject_regular" {
					// Cloud Identity memberships are setup/evidence only; local
					// membership writes use the separately versioned Directory API.
					if want["status"] != float64(400) || actual[i]["status"] != float64(400) {
						t.Errorf("non-security child must be rejected: live=%v local=%v", want["status"], actual[i]["status"])
					}
					continue
				}
				if want["case"] == "lookup.namespace" {
					if actual[i]["status"] != float64(501) {
						t.Errorf("external namespaces must remain explicit unsupported: %v", actual[i])
					}
					continue
				}
				if !reflect.DeepEqual(actual[i], want) {
					a, _ := json.Marshal(actual[i])
					b, _ := json.Marshal(want)
					t.Errorf("%s\nlocal=%s\n live=%s", want["case"], a, b)
				}
			}
		})
	}
}
