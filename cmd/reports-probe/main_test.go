package main

import (
	"testing"

	reports "google.golang.org/api/admin/reports/v1"
)

func TestMatchAuditEventByGroupEmail(t *testing.T) {
	event := &reports.ActivityEvents{Name: "CHANGE_GROUP_NAME", Parameters: []*reports.ActivityEventsParameters{
		nil, {Name: "GROUP_EMAIL", Value: "Probe@Example.Test"},
	}}
	if !eventMatchesGroup(event, "probe@example.test") || eventMatchesGroup(event, "other@example.test") || eventMatchesGroup(nil, "probe@example.test") {
		t.Fatal("event matcher failed to isolate the probe's audit event")
	}
}
