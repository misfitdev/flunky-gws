package oidc

import (
	"crypto/rand"
	"encoding/base64"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

var picker = template.Must(template.New("picker").Parse(`<!doctype html>
<html lang="en">
<head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Choose a Workspace test account</title></head>
<body>
<main>
<h1>Choose a Workspace test account</h1>
<form method="post" action="{{.Action}}">
{{range .Users}}<p><button name="user_id" value="{{.ID}}">{{.Email}}</button></p>{{else}}<p>No active test accounts are available.</p>{{end}}
<button name="cancel" value="1">Cancel</button>
</form>
</main>
</body>
</html>`))

func (s *Server) authorize(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; base-uri 'none'; frame-ancestors 'none'; form-action 'self' https: http:")
	if len(r.URL.RawQuery) > maxAuthQuery {
		oauthError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(values["client_id"]) != 1 || len(values["redirect_uri"]) != 1 {
		oauthError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	clientID, redirectURI := values.Get("client_id"), values.Get("redirect_uri")
	registered, ok := s.client(clientID)
	if !ok || !slices.Contains(registered.RedirectURIs, redirectURI) || !validRedirect(redirectURI) {
		oauthError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	state := ""
	if len(values["state"]) == 1 {
		state = values.Get("state")
	}
	for _, name := range []string{"response_type", "scope", "state", "nonce", "login_hint", "hd", "code_challenge", "code_challenge_method", "prompt", "access_type", "include_granted_scopes"} {
		if len(values[name]) > 1 {
			redirect(w, r, redirectURI, state, "error", "invalid_request")
			return
		}
	}
	fail := func(reason string) { redirect(w, r, redirectURI, state, "error", reason) }
	if values.Get("response_type") != "code" {
		fail("unsupported_response_type")
		return
	}
	scopes, valid := normalizeScopes(values.Get("scope"))
	if !valid {
		fail("invalid_scope")
		return
	}
	challenge, method, valid := proofChallenge(values)
	if !valid {
		fail("invalid_request")
		return
	}
	if hd := values.Get("hd"); hd != "" && hd != "*" && !strings.EqualFold(hd, s.store.OIDCDomain()) {
		fail("access_denied")
		return
	}
	if prompt := values.Get("prompt"); prompt != "" && prompt != "select_account" {
		fail("invalid_request")
		return
	}
	if access := values.Get("access_type"); access != "" && access != "online" {
		fail("invalid_request")
		return
	}
	if granted := values.Get("include_granted_scopes"); granted != "" && granted != "false" {
		fail("invalid_request")
		return
	}

	key := values.Get("login_hint")
	if values.Get("prompt") == "select_account" {
		key = ""
	}
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
		if err := r.ParseForm(); err != nil || key != "" {
			fail("invalid_request")
			return
		}
		if r.PostForm.Get("cancel") == "1" {
			fail("access_denied")
			return
		}
		if len(r.PostForm["user_id"]) != 1 || r.PostForm.Get("user_id") == "" {
			fail("invalid_request")
			return
		}
		key = r.PostForm.Get("user_id")
	}
	if key == "" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = picker.Execute(w, struct {
			Action string
			Users  []User
		}{authorizePath + "?" + r.URL.RawQuery, s.store.OIDCUsers()})
		return
	}
	user, active := s.store.OIDCUser(key)
	if !active {
		fail("access_denied")
		return
	}

	code := rand.Text()
	if !s.saveCode(code, authorizationCode{
		clientID: clientID, redirectURI: redirectURI, user: user, scopes: scopes,
		nonce: values.Get("nonce"), challenge: challenge, method: method,
	}) {
		fail("temporarily_unavailable")
		return
	}
	redirect(w, r, redirectURI, state, "code", code)
}

func (s *Server) saveCode(id string, code authorizationCode) bool {
	if s.trySaveCode(id, code) {
		return true
	}
	s.reclaimRetired(code.clientID)
	return s.trySaveCode(id, code)
}

func (s *Server) trySaveCode(id string, code authorizationCode) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	clientCodes := 0
	for id, entry := range s.codes {
		if !now.Before(entry.expires) {
			delete(s.codes, id)
		} else if entry.clientID == code.clientID {
			clientCodes++
		}
	}
	if len(s.codes) >= maxInFlight || clientCodes >= maxCodesPerClient {
		return false
	}
	code.expires = now.Add(codeTTL)
	s.codes[id] = code
	return true
}

func redirect(w http.ResponseWriter, r *http.Request, redirectURI, state, key, value string) {
	// Only client-owned, validated redirect URIs reach this function.
	parameters := url.Values{key: {value}}
	if state != "" {
		parameters.Set("state", state)
	}
	separator := "?"
	if strings.Contains(redirectURI, "?") {
		separator = "&"
	}
	http.Redirect(w, r, redirectURI+separator+parameters.Encode(), http.StatusSeeOther)
}

func normalizeScopes(raw string) (string, bool) {
	var scopes []string
	for _, scope := range strings.Fields(raw) {
		switch scope {
		case "https://www.googleapis.com/auth/userinfo.email":
			scope = "email"
		case "https://www.googleapis.com/auth/userinfo.profile":
			scope = "profile"
		case "openid", "email", "profile":
		default:
			return "", false
		}
		if !slices.Contains(scopes, scope) {
			scopes = append(scopes, scope)
		}
	}
	return strings.Join(scopes, " "), slices.Contains(scopes, "openid")
}

func proofChallenge(values url.Values) (challenge, method string, valid bool) {
	challenge, method = values.Get("code_challenge"), values.Get("code_challenge_method")
	if !values.Has("code_challenge") {
		return "", "", !values.Has("code_challenge_method")
	}
	if !values.Has("code_challenge_method") {
		method = "plain"
	}
	switch method {
	case "plain":
		return challenge, method, validVerifier(challenge)
	case "S256":
		hash, err := base64.RawURLEncoding.Strict().DecodeString(challenge)
		return challenge, method, err == nil && len(challenge) == 43 && len(hash) == 32
	default:
		return "", "", false
	}
}

func validVerifier(value string) bool {
	if len(value) < 43 || len(value) > 128 {
		return false
	}
	for _, char := range value {
		if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' ||
			char == '-' || char == '.' || char == '_' || char == '~') {
			return false
		}
	}
	return true
}
