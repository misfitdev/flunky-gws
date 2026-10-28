package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHealthAndUnsupportedRoute(t *testing.T) {
	handler := Handler()
	for _, tc := range []struct {
		path string
		want int
	}{
		{"/healthz", http.StatusOK},
		{"/admin/directory/v1/unsupported", http.StatusNotFound},
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if rec.Code != tc.want {
			t.Errorf("GET %s: got %d, want %d", tc.path, rec.Code, tc.want)
		}
	}
}
