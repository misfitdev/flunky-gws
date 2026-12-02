package oidc

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
)

func (s *Server) exchange(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	r.Body = http.MaxBytesReader(w, r.Body, maxTokenForm)
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	form := r.PostForm
	for _, name := range []string{"grant_type", "client_id", "client_secret", "code", "redirect_uri", "code_verifier"} {
		if len(form[name]) > 1 {
			oauthError(w, http.StatusBadRequest, "invalid_request")
			return
		}
	}
	if form.Get("grant_type") == "" {
		oauthError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	if form.Get("grant_type") != "authorization_code" {
		oauthError(w, http.StatusBadRequest, "unsupported_grant_type")
		return
	}
	if form.Get("code") == "" || form.Get("redirect_uri") == "" {
		oauthError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	clientID, ok := s.authenticateClient(r, form)
	if !ok {
		w.Header().Set("WWW-Authenticate", `Basic realm="floci-gws OIDC"`)
		oauthError(w, http.StatusUnauthorized, "invalid_client")
		return
	}

	code, problem := s.beginExchange(form, clientID)
	if problem != "" {
		status := http.StatusBadRequest
		if problem == "temporarily_unavailable" {
			status = http.StatusServiceUnavailable
		}
		oauthError(w, status, problem)
		return
	}
	access, idToken, err := s.mintReservedToken(code)
	if errors.Is(err, errInactiveSubject) {
		oauthError(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	if err != nil {
		oauthError(w, http.StatusInternalServerError, "server_error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token": access, "id_token": idToken, "token_type": "Bearer",
		"expires_in": int(tokenTTL.Seconds()), "scope": code.scopes,
	})
}

func (s *Server) authenticateClient(r *http.Request, form url.Values) (string, bool) {
	id, secret := form.Get("client_id"), form.Get("client_secret")
	if r.Header.Get("Authorization") != "" {
		rawID, rawSecret, ok := r.BasicAuth()
		if !ok || form.Has("client_id") || form.Has("client_secret") {
			return "", false
		}
		var idErr, secretErr error
		id, idErr = url.QueryUnescape(rawID)
		secret, secretErr = url.QueryUnescape(rawSecret)
		if idErr != nil || secretErr != nil {
			return "", false
		}
	}
	registered, ok := s.client(id)
	hash := sha256.Sum256([]byte(secret))
	return id, ok && subtle.ConstantTimeCompare(hash[:], registered.SecretHash[:]) == 1
}

// beginExchange claims the code and reserves capacity in one critical
// section. A temporary capacity failure leaves the code available for retry.
func (s *Server) beginExchange(form url.Values, clientID string) (authorizationCode, string) {
	s.reclaimRetired("")
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	id := form.Get("code")
	code, ok := s.codes[id]
	if !ok {
		return authorizationCode{}, "invalid_grant"
	}
	if !now.Before(code.expires) {
		delete(s.codes, id)
		return authorizationCode{}, "invalid_grant"
	}
	// Another authenticated client cannot redeem this code, so it must not be
	// able to spend it either.
	if code.clientID != clientID {
		return authorizationCode{}, "invalid_grant"
	}
	if code.redirectURI != form.Get("redirect_uri") || !validRedirect(code.redirectURI) || !proofMatches(code, form.Get("code_verifier")) {
		// A failed redemption by the code's own client spends it so a leaked
		// code cannot be retried against the verifier (RFC 9700 section 4.5).
		// Capacity failures below leave it redeemable.
		delete(s.codes, id)
		return authorizationCode{}, "invalid_grant"
	}
	if len(s.accessTokens)+s.exchanging >= maxInFlight {
		for tokenID, entry := range s.accessTokens {
			if !now.Before(entry.expires) {
				delete(s.accessTokens, tokenID)
			}
		}
	}
	if len(s.accessTokens)+s.exchanging >= maxInFlight {
		return authorizationCode{}, "temporarily_unavailable"
	}
	delete(s.codes, id)
	s.exchanging++
	return code, ""
}

var errInactiveSubject = errors.New("OIDC subject is unavailable")

func (s *Server) mintReservedToken(code authorizationCode) (access, idToken string, err error) {
	var issuedAt time.Time
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.exchanging--
		if err == nil && idToken != "" {
			s.accessTokens[access] = accessToken{user: code.user, scopes: code.scopes, expires: issuedAt.Add(tokenTTL)}
		}
	}()
	user, active := s.store.OIDCUser(code.user.ID)
	if !active || !sameSubject(user, code.user) {
		return "", "", errInactiveSubject
	}
	code.user = user
	issuedAt = time.Now()
	access = rand.Text()
	idToken, err = s.signIDToken(code, access, issuedAt)
	return access, idToken, err
}

func proofMatches(code authorizationCode, verifier string) bool {
	if code.method == "" {
		return verifier == ""
	}
	if !validVerifier(verifier) {
		return false
	}
	if code.method == "S256" {
		hash := sha256.Sum256([]byte(verifier))
		verifier = base64.RawURLEncoding.EncodeToString(hash[:])
	}
	return subtle.ConstantTimeCompare([]byte(code.challenge), []byte(verifier)) == 1
}

func (s *Server) userInfo(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	kind, bearer, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(kind, "Bearer") {
		bearer = ""
	}
	s.mu.Lock()
	token, ok := s.accessTokens[bearer]
	if ok && !time.Now().Before(token.expires) {
		delete(s.accessTokens, bearer)
		ok = false
	}
	s.mu.Unlock()

	if ok {
		if user, active := s.store.OIDCUser(token.user.ID); active && sameSubject(user, token.user) {
			writeJSON(w, http.StatusOK, s.identityClaims(user, token.scopes))
			return
		}
	}
	w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
	oauthError(w, http.StatusUnauthorized, "invalid_token")
}

// sameSubject reports whether current is still the account a code or token
// was issued to. Profile fields may change; identity and lifecycle may not.
func sameSubject(current, issued User) bool {
	return current.Email == issued.Email && current.Epoch == issued.Epoch && current.Generation == issued.Generation
}

// Reclaim only credentials observed before the store lookup. The store
// acquires the Workspace request lock, which must precede s.mu.
func (s *Server) reclaimRetired(clientID string) {
	s.mu.Lock()
	allCodes := len(s.codes) >= maxInFlight
	tokensFull := len(s.accessTokens)+s.exchanging >= maxInFlight
	if !allCodes && !tokensFull && clientID == "" {
		s.mu.Unlock()
		return
	}
	codes, tokens := map[string]User{}, map[string]User{}
	users := map[string]struct{}{}
	for id, code := range s.codes {
		if allCodes || clientID != "" && code.clientID == clientID {
			codes[id] = code.user
			users[code.user.ID] = struct{}{}
		}
	}
	if tokensFull {
		for id, token := range s.accessTokens {
			tokens[id] = token.user
			users[token.user.ID] = struct{}{}
		}
	}
	s.mu.Unlock()
	live := make(map[string]User, len(users))
	for id := range users {
		if user, active := s.store.OIDCUser(id); active {
			live[id] = user
		}
	}
	retired := func(user User) bool {
		current, ok := live[user.ID]
		return !ok || !sameSubject(current, user)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, user := range codes {
		if retired(user) {
			delete(s.codes, id)
		}
	}
	for id, user := range tokens {
		if retired(user) {
			delete(s.accessTokens, id)
		}
	}
}
