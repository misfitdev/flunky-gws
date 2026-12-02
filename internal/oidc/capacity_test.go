package oidc

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestPendingCodeLimitIsPerClient(t *testing.T) {
	s := &Server{store: userStore{}, codes: make(map[string]authorizationCode)}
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
		store:        userStore{},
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

// userStore reports every user as active with generation 0.
type userStore struct{ generation uint64 }

func (userStore) OIDCDomain() string { return "example.test" }
func (u userStore) OIDCUser(key string) (User, bool) {
	return User{ID: key, Generation: u.generation}, true
}
func (userStore) OIDCUsers() []User                                             { return nil }
func (userStore) LoadOIDCState(context.Context, string, string) ([]byte, error) { return nil, nil }
func (userStore) SaveOIDCState(context.Context, string, string, []byte) error   { return nil }

func TestRetiredTokensDoNotHoldCapacity(t *testing.T) {
	const redirect = "http://127.0.0.1:8080/callback"
	now := time.Now()
	s := &Server{
		store:        userStore{generation: 1},
		codes:        map[string]authorizationCode{"valid": {clientID: "client", redirectURI: redirect, expires: now.Add(time.Minute), user: User{ID: "u", Generation: 1}}},
		accessTokens: make(map[string]accessToken),
	}
	// Every live token was issued before a state import.
	for i := 0; i < maxInFlight; i++ {
		s.accessTokens[fmt.Sprint(i)] = accessToken{user: User{ID: "u"}, expires: now.Add(time.Hour)}
	}
	form := url.Values{"code": {"valid"}, "redirect_uri": {redirect}}
	if _, problem := s.beginExchange(form, "client"); problem != "" {
		t.Fatalf("exchange after import = %q, want success", problem)
	}
}

type observingUserStore struct {
	userStore
	onLookup func(string)
}

func (s observingUserStore) OIDCUser(key string) (User, bool) {
	s.onLookup(key)
	return s.userStore.OIDCUser(key)
}

func TestReclaimRetiredKeepsCredentialsIssuedDuringLookup(t *testing.T) {
	now := time.Now()
	s := &Server{
		codes:        map[string]authorizationCode{},
		accessTokens: map[string]accessToken{"old": {user: User{ID: "old"}, expires: now.Add(time.Hour)}},
		exchanging:   maxInFlight - 1,
	}
	s.store = observingUserStore{userStore{generation: 1}, func(id string) {
		if id != "old" {
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		user := User{ID: "new", Generation: 1}
		s.codes["new-code"] = authorizationCode{user: user, expires: now.Add(time.Minute)}
		s.accessTokens["new-token"] = accessToken{user: user, expires: now.Add(time.Hour)}
		s.exchanging--
	}}
	s.reclaimRetired("")
	if len(s.codes) != 1 || len(s.accessTokens) != 1 || s.accessTokens["new-token"].user.ID != "new" {
		t.Fatalf("reclamation should only remove the observed old token: codes=%v tokens=%v", s.codes, s.accessTokens)
	}
}

func TestRetiredCodesDoNotHoldClientCapacity(t *testing.T) {
	now := time.Now()
	s := &Server{store: userStore{generation: 1}, codes: make(map[string]authorizationCode)}
	for i := 0; i < maxCodesPerClient; i++ {
		s.codes[fmt.Sprint(i)] = authorizationCode{clientID: "client", user: User{ID: "u"}, expires: now.Add(time.Minute)}
	}
	if !s.saveCode("new", authorizationCode{clientID: "client", user: User{ID: "u", Generation: 1}}) {
		t.Fatal("retired codes exhausted the client's quota")
	}
}
