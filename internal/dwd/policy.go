package dwd

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
)

const scopePrefix = "https://www.googleapis.com/auth/"

const (
	group      = "admin.directory.group"
	groupRO    = group + ".readonly"
	member     = group + ".member"
	memberRO   = member + ".readonly"
	user       = "admin.directory.user"
	userRO     = user + ".readonly"
	alias      = user + ".alias"
	aliasRO    = alias + ".readonly"
	orgUnit    = "admin.directory.orgunit"
	orgUnitRO  = orgUnit + ".readonly"
	security   = user + ".security"
	settings   = "apps.groups.settings"
	audit      = "admin.reports.audit.readonly"
	transfer   = "admin.datatransfer"
	transferRO = transfer + ".readonly"
	identity   = "cloud-identity.groups"
	identityRO = identity + ".readonly"
	sheets     = "spreadsheets"
	sheetsRO   = sheets + ".readonly"
)

type route struct {
	methods string
	path    string
	scopes  []string
	admin   bool
}

const (
	dirPrefix      = "/admin/directory/v1/"
	reportsPrefix  = "/admin/reports/v1/activity/users/*/applications/*"
	transferPrefix = "/admin/datatransfer/v1/"
	sheetsPrefix   = "/v4/spreadsheets"
)

// Each allow rule names an implemented method. An unmatched Workspace route
// never reaches the API handler. Scope strings here omit scopePrefix.
var routes = []route{
	{"GET", dirPrefix + "groups", []string{group, groupRO}, true},
	{"POST", dirPrefix + "groups", []string{group}, true},
	{"GET", dirPrefix + "groups/*", []string{group, groupRO}, true},
	{"PATCH PUT DELETE", dirPrefix + "groups/*", []string{group}, true},
	{"GET", dirPrefix + "groups/*/aliases", []string{group, groupRO}, true},
	{"POST", dirPrefix + "groups/*/aliases", []string{group}, true},
	{"DELETE", dirPrefix + "groups/*/aliases/*", []string{group}, true},
	{"GET", dirPrefix + "groups/*/members", []string{group, member, memberRO, groupRO}, true},
	{"GET", dirPrefix + "groups/*/members/*", []string{group, member, memberRO, groupRO}, true},
	{"GET", dirPrefix + "groups/*/hasMember/*", []string{group, member, memberRO, groupRO}, true},
	{"POST", dirPrefix + "groups/*/members", []string{group, member}, true},
	{"PATCH PUT DELETE", dirPrefix + "groups/*/members/*", []string{group, member}, true},

	{"GET", dirPrefix + "users", []string{user, userRO}, true},
	{"POST", dirPrefix + "users", []string{user}, true},
	{"POST", dirPrefix + "users:createGuest", []string{user}, true},
	{"POST", dirPrefix + "users/watch", []string{user, userRO}, true},
	{"GET", dirPrefix + "users/*", []string{user, userRO}, true},
	{"PATCH PUT DELETE", dirPrefix + "users/*", []string{user}, true},
	{"POST", dirPrefix + "users/*/undelete", []string{user}, true},
	{"POST", dirPrefix + "users/*/makeAdmin", []string{user}, true},
	{"POST", dirPrefix + "users/*/signOut", []string{security}, true},
	{"GET", dirPrefix + "users/*/aliases", []string{user, userRO, alias, aliasRO}, true},
	{"POST", dirPrefix + "users/*/aliases", []string{user, alias}, true},
	{"POST", dirPrefix + "users/*/aliases/watch", []string{user, userRO, alias, aliasRO}, true},
	{"DELETE", dirPrefix + "users/*/aliases/*", []string{user, alias}, true},
	{"GET", dirPrefix + "users/*/photos/thumbnail", []string{user, userRO}, true},
	{"PATCH PUT DELETE", dirPrefix + "users/*/photos/thumbnail", []string{user}, true},
	{"GET", dirPrefix + "customer/*/orgunits", []string{orgUnit, orgUnitRO}, true},
	{"POST", dirPrefix + "customer/*/orgunits", []string{orgUnit}, true},
	{"GET", dirPrefix + "customer/*/orgunits/**", []string{orgUnit, orgUnitRO}, true},
	{"PATCH PUT DELETE", dirPrefix + "customer/*/orgunits/**", []string{orgUnit}, true},
	{"POST", "/admin/directory_v1/channels/stop", []string{user, userRO, alias, aliasRO}, true},
	{"POST", dirPrefix + "channels/stop", []string{user, userRO, alias, aliasRO}, true},

	{"GET PATCH PUT", "/groups/v1/groups/*", []string{settings}, true},
	{"GET", reportsPrefix, []string{audit}, true},
	{"POST", reportsPrefix + "/watch", []string{audit}, true},
	{"POST", "/admin/reports_v1/channels/stop", []string{audit}, true},
	{"GET", transferPrefix + "applications", []string{transfer, transferRO}, true},
	{"GET", transferPrefix + "applications/*", []string{transfer, transferRO}, true},
	{"GET", transferPrefix + "transfers", []string{transfer, transferRO}, true},
	{"POST", transferPrefix + "transfers", []string{transfer}, true},
	{"GET", transferPrefix + "transfers/*", []string{transfer, transferRO}, true},

	{"GET", "/v1/groups:lookup", []string{identity, identityRO}, true},
	{"GET", "/v1/groups/*", []string{identity, identityRO}, true},
	{"PATCH", "/v1/groups/*", []string{identity}, true},
	{"POST", sheetsPrefix, []string{sheets}, false},
	{"GET", sheetsPrefix + "/*", []string{sheets, sheetsRO}, false},
	{"POST", sheetsPrefix + "/*:batchUpdate", []string{sheets}, false},
	{"GET", sheetsPrefix + "/*/values/**", []string{sheets, sheetsRO}, false},
	{"PUT", sheetsPrefix + "/*/values/**", []string{sheets}, false},
	{"POST", sheetsPrefix + "/*/values/**:clear", []string{sheets}, false},
}

func workspacePath(path string) bool {
	for _, prefix := range []string{dirPrefix, "/admin/directory_v1/", "/groups/v1/groups/", "/admin/reports/v1/", "/admin/reports_v1/", transferPrefix, "/v1/groups/", sheetsPrefix + "/"} {
		if strings.HasPrefix(path, prefix) || path == strings.TrimSuffix(prefix, "/") {
			return true
		}
	}
	return path == "/v1/groups:lookup"
}

func policyFor(method, path string) (route, bool) {
	pieces := strings.Split(strings.Trim(path, "/"), "/")
	for i, piece := range pieces {
		decoded, err := url.PathUnescape(piece)
		if err != nil {
			return route{}, false
		}
		pieces[i] = decoded
	}
	if (method == http.MethodGet || method == http.MethodPut) &&
		len(pieces) >= 5 && pieces[0] == "v4" && pieces[1] == "spreadsheets" && pieces[3] == "values" &&
		strings.HasSuffix(pieces[len(pieces)-1], ":clear") {
		return route{}, false
	}
	for _, rule := range routes {
		if slices.Contains(strings.Fields(rule.methods), method) && matches(rule.path, pieces) {
			return rule, true
		}
	}
	return route{}, false
}

// ** consumes the remaining decoded path, which matters for Directory org-unit
// paths and the sheet ranges that may include a slash in a quoted tab name.
func matches(pattern string, pieces []string) bool {
	expected := strings.Split(strings.TrimPrefix(pattern, "/"), "/")
	for i, part := range expected {
		if i >= len(pieces) {
			return false
		}
		if suffix, ok := strings.CutPrefix(part, "**"); ok {
			tail := strings.Join(pieces[i:], "/")
			return len(tail) > len(suffix) && strings.HasSuffix(tail, suffix)
		}
		if pieces[i] == "" {
			return false
		}
		if suffix, ok := strings.CutPrefix(part, "*"); ok {
			if len(pieces[i]) <= len(suffix) || !strings.HasSuffix(pieces[i], suffix) {
				return false
			}
		} else if pieces[i] != part {
			return false
		}
	}
	return len(pieces) == len(expected)
}

func acceptedScope(scope string) bool {
	name, ok := strings.CutPrefix(scope, scopePrefix)
	if !ok {
		return false
	}
	for _, rule := range routes {
		if slices.Contains(rule.scopes, name) {
			return true
		}
	}
	return false
}

func (rule route) authorize(scopes []string, subject Subject) bool {
	return (!rule.admin || subject.Admin) && slices.ContainsFunc(rule.scopes, func(name string) bool {
		return slices.Contains(scopes, scopePrefix+name)
	})
}

func fixturePath(path string) bool {
	return path == "/_floci/state" || path == "/_floci/fixtures" || strings.HasPrefix(path, "/_floci/fixtures/")
}

func bearerToken(r *http.Request) string {
	vals := r.Header.Values("Authorization")
	if len(vals) != 1 {
		return ""
	}
	parts := strings.Fields(vals[0])
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return ""
	}
	return parts[1]
}
