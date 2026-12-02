package oidc

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

func TestExpiredCodeAndAccessToken(t *testing.T) {
	now := time.Now()
	server := &Server{
		codes:        map[string]authorizationCode{"expired": {expires: now}},
		accessTokens: map[string]accessToken{"expired": {expires: now}},
	}
	if _, problem := server.beginExchange(url.Values{"code": {"expired"}}, ""); problem != "invalid_grant" {
		t.Fatal("expired code was accepted")
	}
	if _, exists := server.codes["expired"]; exists {
		t.Fatal("expired code was retained")
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, userInfoPath, nil)
	r.Header.Set("Authorization", "Bearer expired")
	server.userInfo(w, r)
	if w.Code != http.StatusUnauthorized || w.Header().Get("WWW-Authenticate") != `Bearer error="invalid_token"` {
		t.Fatalf("expired access token returned HTTP %d and headers %v", w.Code, w.Header())
	}
	if _, exists := server.accessTokens["expired"]; exists {
		t.Fatal("expired access token was retained")
	}
}
