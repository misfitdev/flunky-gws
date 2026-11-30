package oidc

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"net/http"
	"net/url"
	"strings"
	"time"
)

func (s *Server) exchange(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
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
	if form.Get("grant_type") != "authorization_code" {
		oauthError(w, http.StatusBadRequest, "unsupported_grant_type")
		return
	}
	clientID, ok := s.authenticateClient(r, form)
	if !ok {
		w.Header().Set("WWW-Authenticate", `Basic realm="floci-gws OIDC"`)
		oauthError(w, http.StatusUnauthorized, "invalid_client")
		return
	}

	now := time.Now()
	code, ok := s.consumeCode(form, clientID, now)
	if !ok {
		oauthError(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	user, active := s.store.OIDCUser(code.user.ID)
	if !active || user.Email != code.user.Email {
		oauthError(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	code.user = user
	access := rand.Text()
	idToken, err := s.signIDToken(code, access, now)
	if err != nil {
		oauthError(w, http.StatusInternalServerError, "server_error")
		return
	}
	if !s.saveAccessToken(access, code, now) {
		oauthError(w, http.StatusServiceUnavailable, "temporarily_unavailable")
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

func (s *Server) consumeCode(form url.Values, clientID string, now time.Time) (authorizationCode, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := form.Get("code")
	code, ok := s.codes[id]
	if !ok {
		return authorizationCode{}, false
	}
	if !now.Before(code.expires) {
		delete(s.codes, id)
		return authorizationCode{}, false
	}
	if code.clientID != clientID || code.redirectURI != form.Get("redirect_uri") || !proofMatches(code, form.Get("code_verifier")) {
		return authorizationCode{}, false
	}
	delete(s.codes, id)
	return code, true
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

func (s *Server) saveAccessToken(access string, code authorizationCode, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.accessTokens) >= maxInFlight {
		for id, entry := range s.accessTokens {
			if !now.Before(entry.expires) {
				delete(s.accessTokens, id)
			}
		}
	}
	if len(s.accessTokens) >= maxInFlight {
		return false
	}
	s.accessTokens[access] = accessToken{user: code.user, scopes: code.scopes, expires: now.Add(tokenTTL)}
	return true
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
		if user, active := s.store.OIDCUser(token.user.ID); active && user.Email == token.user.Email {
			writeJSON(w, http.StatusOK, s.identityClaims(token.user, token.scopes))
			return
		}
	}
	w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
	oauthError(w, http.StatusUnauthorized, "invalid_token")
}
