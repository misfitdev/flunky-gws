package dwd

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestMethodPolicyScopeAndRole(t *testing.T) {
	for _, tc := range []struct {
		method, path, scope string
		admin, allowed      bool
	}{
		{"GET", "/admin/directory/v1/groups/1/members", memberRO, true, true},
		{"POST", "/admin/directory/v1/groups/1/members", memberRO, true, false},
		{"POST", "/admin/directory/v1/groups/1/members", member, true, true},
		{"POST", "/admin/directory/v1/users/watch", userRO, true, true},
		{"POST", "/admin/directory/v1/users/1/aliases/watch", aliasRO, true, true},
		{"DELETE", "/admin/directory/v1/users/1/aliases/user@example.test", aliasRO, true, false},
		{"POST", "/admin/directory_v1/channels/stop", aliasRO, true, true},
		{"POST", "/admin/directory/v1/users/1/signOut", user, true, false},
		{"POST", "/admin/directory/v1/users/1/signOut", security, true, true},
		{"GET", "/admin/directory/v1/customer/my_customer/orgunits/Engineering/Platform", orgUnitRO, true, true},
		{"GET", "/admin/directory/v1/customer/my_customer/orgunits//Engineering/Platform", orgUnitRO, true, true},
		{"GET", "/admin/directory/v1/groups/group%2Fopaque/members", memberRO, true, true},
		{"PATCH", "/admin/directory/v1/customer/my_customer/orgunits/Engineering/Platform", orgUnitRO, true, false},
		{"GET", "/groups/v1/groups/team@example.test", settings, false, false},
		{"POST", "/admin/reports_v1/channels/stop", audit, true, true},
		{"POST", "/admin/datatransfer/v1/transfers", transferRO, true, false},
		{"PATCH", "/v1/groups/1", identityRO, true, false},
		{"GET", "/v4/spreadsheets/2/values/'Ops/Team'!A1", sheetsRO, false, true},
		{"POST", "/v4/spreadsheets/2/values/'Ops/Team'!A1:clear", sheets, false, true},
		{"POST", "/v4/spreadsheets/2:batchUpdate", sheetsRO, false, false},
		{"POST", "/v4/spreadsheets/2/values/A1:clear", sheetsRO, false, false},
	} {
		rule, ok := policyFor(tc.method, tc.path)
		if !ok {
			t.Errorf("missing method rule for %s %s", tc.method, tc.path)
			continue
		}
		actual := rule.authorize([]string{scopePrefix + tc.scope}, Subject{Admin: tc.admin})
		if actual != tc.allowed {
			t.Errorf("%s %s with %s and admin=%t: allowed=%t, want %t", tc.method, tc.path, tc.scope, tc.admin, actual, tc.allowed)
		}
	}
	for _, unknown := range []string{
		"/admin/directory/v1/users/1/tokens", "/v1/groups/1/memberships", "/v4/spreadsheets/1/metadata",
	} {
		if _, ok := policyFor(http.MethodGet, unknown); ok {
			t.Errorf("unimplemented route %s was allowed", unknown)
		}
	}
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		if _, ok := policyFor(method, "/v4/spreadsheets/2/values/'Ops%2FTeam'!A1%3Aclear"); ok {
			t.Errorf("%s matched the POST-only Sheets clear action", method)
		}
	}
}

func TestAccessTokenExpiresAtDeadline(t *testing.T) {
	now := time.Now()
	a := Authority{now: func() time.Time { return now }, tokens: make(map[[32]byte]accessToken)}
	token, ok := a.issue(Subject{ID: "1", Email: "admin@example.test"}, "123", []string{scopePrefix + group}, now)
	if !ok {
		t.Fatal("failed to issue test token")
	}
	now = now.Add(tokenTTL)
	r := httptest.NewRequest(http.MethodGet, "/admin/directory/v1/groups", nil)
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	if a.Authorize(w, r) || w.Code != http.StatusUnauthorized || len(a.tokens) != 0 {
		t.Fatalf("expired access token: HTTP %d, retained=%d", w.Code, len(a.tokens))
	}
}
