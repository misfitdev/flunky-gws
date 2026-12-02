package directory

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestUserWritesPreserveServerOwnedGuestClassification(t *testing.T) {
	d, err := NewForDomain("example.test")
	if err != nil {
		t.Fatal(err)
	}
	for _, req := range []struct {
		method, path, body string
	}{
		{"POST", "/users", `{"primaryEmail":"user@example.test","password":"probe-password","name":{"givenName":"Test","familyName":"User"},"isGuestUser":true}`},
		{"POST", "/users:createGuest", `{"primaryGuestEmail":"guest@outside.test"}`},
		{"PATCH", "/users/guest@outside.test", `{"isGuestUser":false,"guestAccountInfo":null}`},
	} {
		w := httptest.NewRecorder()
		d.ServeHTTP(w, httptest.NewRequest(req.method, "/admin/directory/v1"+req.path, strings.NewReader(req.body)))
		if w.Code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", req.method, req.path, w.Code, w.Body)
		}
	}
	guest := d.findWorkspaceUserLocked("guest@outside.test")
	user := d.findWorkspaceUserLocked("user@example.test")
	if !d.activeWorkspaceUser(user) || guest == nil || guest.data["isGuestUser"] != true ||
		guest.data["guestAccountInfo"] == nil || d.activeWorkspaceUser(guest) {
		t.Fatal("profile data altered guest classification")
	}
}
