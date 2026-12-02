package oidc

import (
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestPendingCodeLimitIsPerClient(t *testing.T) {
	s := &Server{codes: make(map[string]authorizationCode)}
	for i := 0; i < maxCodesPerClient; i++ {
		if !s.saveCode(fmt.Sprint(i), authorizationCode{clientID: "one"}) {
			t.Fatalf("code %d declined before the client limit", i)
		}
	}
	if s.saveCode("too-many", authorizationCode{clientID: "one"}) ||
		!s.saveCode("independent", authorizationCode{clientID: "two"}) {
		t.Fatal("one client must not exhaust the pending capacity of another")
	}
}

func TestTokenCapacityDoesNotSpendCode(t *testing.T) {
	const redirect = "http://127.0.0.1:8080/callback"
	now := time.Now()
	s := &Server{
		codes:        map[string]authorizationCode{"valid": {clientID: "client", redirectURI: redirect, expires: now.Add(time.Minute)}},
		accessTokens: make(map[string]accessToken),
	}
	for i := 0; i < maxInFlight; i++ {
		s.accessTokens[fmt.Sprint(i)] = accessToken{expires: now.Add(time.Hour)}
	}
	form := url.Values{"code": {"valid"}, "redirect_uri": {redirect}}
	if _, problem := s.beginExchange(form, "client"); problem != "temporarily_unavailable" {
		t.Fatalf("capacity failure = %q", problem)
	}
	delete(s.accessTokens, "0")
	if _, problem := s.beginExchange(form, "client"); problem != "" || s.exchanging != 1 {
		t.Fatalf("retry failed: %q, reserved=%d", problem, s.exchanging)
	}
	if _, problem := s.beginExchange(form, "client"); problem != "invalid_grant" {
		t.Fatalf("code claimed twice: %q", problem)
	}
}

func TestRegistrationMustFitEscapedTokenForm(t *testing.T) {
	for _, secret := range []string{strings.Repeat("x", maxTokenForm), strings.Repeat("+", maxTokenForm/2)} {
		if _, err := validateClient(ClientRegistration{ID: "fixture", Secret: secret,
			RedirectURIs: []string{"http://127.0.0.1:8080/callback"},
		}); err == nil {
			t.Fatal("accepted credentials that cannot fit the form")
		}
	}
}
