package directory

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/misfitdev/floci-gws/internal/callback"
)

func TestHTTPCallbackDestinationPolicy(t *testing.T) {
	parse := func(raw string) *url.URL {
		t.Helper()
		value, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	t.Setenv("FLOCI_GWS_HTTP_CALLBACK_HOSTS", "app,host.docker.internal")
	for _, raw := range []string{"http://127.0.0.1:3000/hook", "http://[::1]:3000/hook", "http://app:3000/hook", "http://host.docker.internal:3000/hook", "https://callback.example/hook"} {
		if !callback.Allowed(parse(raw)) {
			t.Fatalf("valid callback rejected: %s", raw)
		}
	}
	for _, raw := range []string{"http://internal.example/hook", "http://192.168.1.2/hook", "ftp://app/hook", "http://user:pass@app/hook", "http://app/hook#fragment"} {
		if callback.Allowed(parse(raw)) {
			t.Fatalf("callback accepted outside policy: %s", raw)
		}
	}
}

func TestActivityAndWatchQueueCommitAndIsolation(t *testing.T) {
	d := New()
	insert := func(address string) *record {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/admin/directory/v1/groups", strings.NewReader(`{"email":"`+address+`","name":"floci-gcp-test"}`))
		result, _, err := d.insertGroup(r)
		if err != nil {
			t.Fatal(err)
		}
		return d.groups[str(result.(object), "id")]
	}
	first := insert("floci-gcp-first@example.test")
	second := insert("floci-gcp-second@example.test")
	makeWatch := func(id, groupID string, active bool, expires time.Time) *watchRegistration {
		watch := &watchRegistration{
			channel: object{"id": id}, kind: "reports", application: "admin", userKey: "all",
			eventName: "CHANGE_GROUP_NAME", filterParameter: "GROUP_EMAIL", filterResourceID: str(d.groups[groupID].data, "email"), expires: expires,
			queue: make(chan notice, 4),
		}
		watch.active.Store(active)
		d.watches[id] = watch
		return watch
	}
	future := time.Now().Add(time.Hour)
	matching := makeWatch("matching", str(first.data, "id"), true, future)
	other := makeWatch("other", str(second.data, "id"), true, future)
	expired := makeWatch("expired", str(first.data, "id"), true, time.Now().Add(-time.Hour))
	stopped := makeWatch("stopped", str(first.data, "id"), false, future)
	patch := func(group *record, name string) error {
		r := httptest.NewRequest(http.MethodPatch, "/admin/directory/v1/groups/"+str(group.data, "id"), strings.NewReader(`{"name":"`+name+`"}`))
		_, _, err := d.changeGroup(r, group)
		return err
	}
	before := len(d.activities)
	if err := patch(first, ""); err == nil {
		t.Fatal("invalid mutation succeeded")
	}
	if len(d.activities) != before || len(matching.queue) != 0 {
		t.Fatal("rejected mutation created activity or notice")
	}
	if err := patch(first, "floci-gcp-renamed"); err != nil {
		t.Fatal(err)
	}
	if len(d.activities) != before+1 || len(matching.queue) != 1 || len(other.queue) != 0 || len(expired.queue) != 0 || len(stopped.queue) != 0 {
		t.Fatal("activity or notice escaped its matching active channel")
	}
	d.stopWatchLocked(matching)
	if err := patch(first, "floci-gcp-renamed-again"); err != nil {
		t.Fatal(err)
	}
	if len(matching.queue) != 1 {
		t.Fatal("stopped channel received a notice")
	}
	if err := patch(second, "floci-gcp-other-renamed"); err != nil {
		t.Fatal(err)
	}
	if len(other.queue) != 1 {
		t.Fatal("other group channel missed its matching notice")
	}
}
