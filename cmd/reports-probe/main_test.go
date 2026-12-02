package main

import (
	"context"
	"encoding/json"
	"github.com/misfitdev/floci-gws/internal/probegroup"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	directory "google.golang.org/api/admin/directory/v1"
	reports "google.golang.org/api/admin/reports/v1"
	"google.golang.org/api/option"
)

func TestMatchAuditEventByGroupEmail(t *testing.T) {
	event := &reports.ActivityEvents{Name: "CHANGE_GROUP_NAME", Parameters: []*reports.ActivityEventsParameters{
		nil, {Name: "GROUP_EMAIL", Value: "Probe@Example.Test"},
	}}
	if !eventMatchesGroup(event, "probe@example.test") || eventMatchesGroup(event, "other@example.test") || eventMatchesGroup(nil, "probe@example.test") {
		t.Fatal("event matcher failed to isolate the probe's audit event")
	}
}

func TestAmbiguousCreateIsCleanedUpOrReported(t *testing.T) {
	cleanupDelay, unconfirmedCleanup, probegroup.UnconfirmedRetryInterval = 0, 300*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { probegroup.UnconfirmedRetryInterval = 2 * time.Second })
	for _, tc := range []struct {
		name      string
		committed bool
		want      string
	}{
		{"committed", true, "cleanup found and deleted it"},
		{"never visible", false, "verify it manually"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requested, groupName string
			deleted := false
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/admin/directory/v1/groups":
					var group directory.Group
					if err := json.NewDecoder(r.Body).Decode(&group); err != nil {
						t.Error(err)
					}
					requested, groupName = group.Email, group.Name
					// The create commits but the response is lost.
					http.Error(w, "upstream reset", http.StatusBadGateway)
				case r.Method == http.MethodGet && (r.URL.Path == "/admin/directory/v1/groups/"+requested || r.URL.Path == "/admin/directory/v1/groups/g1"):
					if !tc.committed || deleted {
						http.Error(w, `{"error":{"code":404}}`, http.StatusNotFound)
						return
					}
					_ = json.NewEncoder(w).Encode(directory.Group{Id: "g1", Email: requested, Name: groupName})
				case r.Method == http.MethodDelete && r.URL.Path == "/admin/directory/v1/groups/g1":
					deleted = true
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
					http.Error(w, "unexpected", http.StatusBadRequest)
				}
			}))
			defer srv.Close()
			opts := []option.ClientOption{option.WithoutAuthentication(), option.WithEndpoint(srv.URL + "/")}
			dir, err := directory.NewService(t.Context(), opts...)
			if err != nil {
				t.Fatal(err)
			}
			rep, err := reports.NewService(t.Context(), opts...)
			if err != nil {
				t.Fatal(err)
			}
			err = probe(t.Context(), dir, rep, "example.test", func(context.Context) (*directory.Service, error) { return dir, nil })
			if err == nil || !strings.Contains(err.Error(), requested) || !strings.Contains(err.Error(), tc.want) || deleted != tc.committed {
				t.Fatalf("error %v, deleted %v; want %q naming %q", err, deleted, tc.want, requested)
			}
		})
	}
}
