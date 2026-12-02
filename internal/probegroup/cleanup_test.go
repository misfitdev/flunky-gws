package probegroup

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	directory "google.golang.org/api/admin/directory/v1"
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
