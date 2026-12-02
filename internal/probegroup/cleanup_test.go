package probegroup

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	directory "google.golang.org/api/admin/directory/v1"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
)

func TestDeleteRequiresExactFixtureIdentity(t *testing.T) {
	for _, destination := range []string{"probe-renamed@example.test", "probe-other@example.test"} {
		t.Run(destination, func(t *testing.T) {
			var deletes atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/admin/directory/v1/groups/test-id" {
					t.Errorf("unexpected lookup %s", r.URL.Path)
					http.NotFound(w, r)
					return
				}
				if r.Method == http.MethodDelete {
					deletes.Add(1)
					w.WriteHeader(http.StatusNoContent)
					return
				}
				fmt.Fprintf(w, `{"id":"test-id","email":%q,"name":""}`, destination)
			}))
			defer srv.Close()
			api, err := directory.NewService(t.Context(), option.WithoutAuthentication(), option.WithEndpoint(srv.URL+"/"))
			if err != nil {
				t.Fatal(err)
			}
			err = Delete(t.Context(), api, "test-id", []string{"probe-original@example.test", "probe-renamed@example.test"}, 0)
			want := destination == "probe-renamed@example.test"
			if want != (err == nil) || want != (deletes.Load() == 1) {
				t.Fatalf("cleanup result = %v, deletes = %d, want success %t", err, deletes.Load(), want)
			}
		})
	}
}

func TestRejectedDeleteDoesNotTurnMissingLookupIntoSuccess(t *testing.T) {
	for _, status := range []int{http.StatusTooManyRequests, http.StatusBadGateway} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var reads atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodDelete {
					http.Error(w, "delete did not return success", status)
					return
				}
				if reads.Add(1) == 1 {
					fmt.Fprint(w, `{"id":"test-id","email":"fixture@example.test"}`)
					return
				}
				http.NotFound(w, r)
			}))
			defer srv.Close()
			api, err := directory.NewService(t.Context(), option.WithoutAuthentication(), option.WithEndpoint(srv.URL+"/"))
			if err != nil {
				t.Fatal(err)
			}
			err = Delete(t.Context(), api, "test-id", []string{"fixture@example.test"}, 0)
			if (err != nil) != (status == http.StatusTooManyRequests) {
				t.Fatalf("delete HTTP %d followed by 404: %v", status, err)
			}
		})
	}
}

func TestDeleteUnconfirmedRequiresRunIdentity(t *testing.T) {
	for _, test := range []struct {
		name, lookup string
		status       int
		deleted      bool
	}{
		{"owned", `{"id":"g1","email":"probe@example.test","name":"probe-run"}`, 200, true},
		{"foreign name", `{"id":"g1","email":"probe@example.test","name":"someone-else"}`, 200, false},
		{"alias of other group", `{"id":"g1","email":"other@example.test","name":"probe-run"}`, 200, false},
		{"never visible", `{"error":{"code":404,"message":"not found"}}`, 404, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			var deletes atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodDelete && r.URL.Path == "/admin/directory/v1/groups/g1":
					deletes.Add(1)
					w.WriteHeader(http.StatusNoContent)
				case r.Method == http.MethodGet && r.URL.Path == "/admin/directory/v1/groups/g1":
					fmt.Fprint(w, test.lookup)
				case r.Method == http.MethodGet && r.URL.Path == "/admin/directory/v1/groups/probe@example.test":
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(test.status)
					fmt.Fprint(w, test.lookup)
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			api, err := directory.NewService(t.Context(), option.WithoutAuthentication(), option.WithEndpoint(srv.URL+"/"))
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
			defer cancel()
			err = DeleteUnconfirmed(ctx, api, "probe@example.test", "probe-run", 0)
			if test.deleted != (err == nil) || test.deleted != (deletes.Load() == 1) {
				t.Fatalf("err=%v deletes=%d, want deleted %t", err, deletes.Load(), test.deleted)
			}
			if err != nil && !strings.Contains(err.Error(), "probe@example.test") {
				t.Fatalf("error does not name the address for manual verification: %v", err)
			}
		})
	}
}

func TestCreateOutcomeUnknown(t *testing.T) {
	for _, test := range []struct {
		err  error
		want bool
	}{
		{nil, false},
		{errors.New("connection reset"), true},
		{&googleapi.Error{Code: 502}, true},
		{&googleapi.Error{Code: 409}, false},
		{&googleapi.Error{Code: 400}, false},
	} {
		if got := CreateOutcomeUnknown(test.err); got != test.want {
			t.Errorf("CreateOutcomeUnknown(%v) = %t", test.err, got)
		}
	}
}

func TestDeleteUnconfirmedWaitsForLatePropagation(t *testing.T) {
	UnconfirmedRetryInterval = 10 * time.Millisecond
	t.Cleanup(func() { UnconfirmedRetryInterval = 2 * time.Second })
	var lookups, deletes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/admin/directory/v1/groups/probe@example.test":
			// The committed create becomes visible only after ten lookups.
			if lookups.Add(1) <= 10 || deletes.Load() > 0 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"error":{"code":404,"message":"not found"}}`)
				return
			}
			fmt.Fprint(w, `{"id":"g1","email":"probe@example.test","name":"probe-run"}`)
		case r.Method == http.MethodDelete && r.URL.Path == "/admin/directory/v1/groups/g1":
			deletes.Add(1)
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/admin/directory/v1/groups/g1":
			if deletes.Load() == 0 {
				fmt.Fprint(w, `{"id":"g1","email":"probe@example.test","name":"probe-run"}`)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"error":{"code":404,"message":"not found"}}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	api, err := directory.NewService(t.Context(), option.WithoutAuthentication(), option.WithEndpoint(srv.URL+"/"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := DeleteUnconfirmed(ctx, api, "probe@example.test", "probe-run", 0); err != nil || deletes.Load() != 1 {
		t.Fatalf("late-visible group: err=%v deletes=%d", err, deletes.Load())
	}
}

func TestDeleteUnconfirmedDoesNotStartDeleteItCannotFinish(t *testing.T) {
	UnconfirmedRetryInterval = 10 * time.Millisecond
	t.Cleanup(func() { UnconfirmedRetryInterval = 2 * time.Second })
	start := time.Now()
	var deletes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/admin/directory/v1/groups/probe@example.test":
			// Visible only in the last 15% of the budget, too late to verify
			// and delete it before the deadline.
			if time.Since(start) < 850*time.Millisecond {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"error":{"code":404,"message":"not found"}}`)
				return
			}
			fmt.Fprint(w, `{"id":"g1","email":"probe@example.test","name":"probe-run"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/admin/directory/v1/groups/g1":
			time.Sleep(100 * time.Millisecond)
			fmt.Fprint(w, `{"id":"g1","email":"probe@example.test","name":"probe-run"}`)
		case r.Method == http.MethodDelete && r.URL.Path == "/admin/directory/v1/groups/g1":
			deletes.Add(1)
			time.Sleep(100 * time.Millisecond)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	api, err := directory.NewService(t.Context(), option.WithoutAuthentication(), option.WithEndpoint(srv.URL+"/"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithDeadline(t.Context(), start.Add(time.Second))
	defer cancel()
	err = DeleteUnconfirmed(ctx, api, "probe@example.test", "probe-run", 0)
	if err == nil || !strings.Contains(err.Error(), "verify it manually") || deletes.Load() != 0 {
		t.Fatalf("err=%v deletes=%d, want a manual-verification report and no half-finished delete", err, deletes.Load())
	}
}
