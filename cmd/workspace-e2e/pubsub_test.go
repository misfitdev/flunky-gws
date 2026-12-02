package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"google.golang.org/api/option"
	"google.golang.org/api/pubsub/v1"
)

func TestPublishReadbackRequiresCurrentMessage(t *testing.T) {
	var pulls atomic.Int32
	var acknowledged atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, ":publish"):
			fmt.Fprint(w, `{"messageIds":["current"]}`)
		case strings.HasSuffix(r.URL.Path, ":pull"):
			switch pulls.Add(1) {
			case 1:
				fmt.Fprint(w, `{}`)
			case 2:
				fmt.Fprint(w, `{"receivedMessages":[{"ackId":"old-ack","message":{"messageId":"old","data":"ZTJl"}}]}`)
			default:
				fmt.Fprint(w, `{"receivedMessages":[{"ackId":"current-ack","message":{"messageId":"current","data":"ZTJl"}}]}`)
			}
		case strings.HasSuffix(r.URL.Path, ":acknowledge"):
			var request pubsub.AcknowledgeRequest
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil || len(request.AckIds) != 1 || request.AckIds[0] != "current-ack" {
				t.Errorf("acknowledged the wrong message: %+v (%v)", request, err)
				http.Error(w, "wrong message", http.StatusBadRequest)
				return
			}
			acknowledged.Store(true)
			fmt.Fprint(w, `{}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	ps, err := pubsub.NewService(t.Context(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	s := scenario{ps: ps}
	err = s.publishAndVerify(t.Context(), "projects/test/topics/events", "projects/test/subscriptions/events", "ZTJl")
	if err != nil || pulls.Load() != 3 || !acknowledged.Load() {
		t.Fatalf("readback: pulls=%d ack=%t err=%v", pulls.Load(), acknowledged.Load(), err)
	}
}
