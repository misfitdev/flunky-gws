package server_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/coreos/go-oidc/v3/oidc"
	emulator "github.com/misfitdev/floci-gws/internal/oidc"
	"github.com/misfitdev/floci-gws/internal/server"
	"golang.org/x/oauth2"
	directory "google.golang.org/api/admin/directory/v1"
	"google.golang.org/api/option"
)

const (
	oidcClientID     = "oidc-test"
	oidcClientSecret = "secret: for% test"
	oidcCallback     = "http://127.0.0.1:8000/callback?app=local"
	oidcEmail        = "local@example.test"
)

type oidcTestServer struct {
	*httptest.Server
	handler atomic.Value
	closeDB func() error
}

func newOIDCTestServer(t *testing.T, path string) *oidcTestServer {
	t.Helper()
	test := &oidcTestServer{}
	test.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		test.handler.Load().(http.HandlerFunc)(w, r)
	}))
	test.Server.Start()
	t.Cleanup(func() {
		test.Server.Close()
		if test.closeDB != nil {
			if err := test.closeDB(); err != nil {
				t.Error(err)
			}
		}
	})
	test.open(t, path)
	return test
}

func (test *oidcTestServer) open(t *testing.T, path string) {
	t.Helper()
	handler, closeDB, err := server.Open(t.Context(), "example.test", path, server.OIDCConfig{
		Issuer: test.URL,
		Clients: []emulator.ClientRegistration{{
			ID: oidcClientID, Secret: oidcClientSecret, RedirectURIs: []string{oidcCallback},
		}, {
			ID: oidcClientID + "-other", Secret: oidcClientSecret + "-other", RedirectURIs: []string{oidcCallback},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	test.handler.Store(http.HandlerFunc(handler.ServeHTTP))
	test.closeDB = closeDB
}

func (test *oidcTestServer) setup(t *testing.T) (*directory.Service, *oidc.Provider, oauth2.Config) {
	t.Helper()
	dir, err := directory.NewService(t.Context(), option.WithEndpoint(test.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	provider, err := oidc.NewProvider(t.Context(), test.URL)
	if err != nil {
		t.Fatal(err)
	}
	config := oauth2.Config{
		ClientID: oidcClientID, ClientSecret: oidcClientSecret, Endpoint: provider.Endpoint(),
		RedirectURL: oidcCallback, Scopes: []string{"openid", "email", "profile"},
	}
	return dir, provider, config
}

func oidcUser(t *testing.T, dir *directory.Service, email string, archived bool) *directory.User {
	t.Helper()
	user, err := dir.Users.Insert(&directory.User{
		Password: "test-only-password", PrimaryEmail: email, Archived: archived,
		Name: &directory.UserName{GivenName: "Local", FamilyName: "User"},
	}).Do()
	if err != nil {
		t.Fatal(err)
	}
	return user
}

func oidcRequest(t *testing.T, method, address string, body io.Reader, contentType, bearer string) (int, http.Header, string) {
	t.Helper()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(t.Context(), method, address, body)
	if err != nil {
		t.Fatal(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, res.Header, string(raw)
}

func oidcRedirect(t *testing.T, method, address string, form url.Values) url.Values {
	t.Helper()
	status, headers, body := oidcRequest(t, method, address, strings.NewReader(form.Encode()), "application/x-www-form-urlencoded", "")
	if status != http.StatusSeeOther || !strings.HasPrefix(headers.Get("Location"), oidcCallback+"&") {
		t.Fatalf("expected callback, got HTTP %d, location %q: %s", status, headers.Get("Location"), body)
	}
	callback, err := url.Parse(headers.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	return callback.Query()
}

func TestOIDCStandardClient(t *testing.T) {
	test := newOIDCTestServer(t, "")
	dir, provider, config := test.setup(t)
	user := oidcUser(t, dir, oidcEmail, false)
	archived := oidcUser(t, dir, "archived@example.test", true)
	suspended := oidcUser(t, dir, "suspended@example.test", false)
	if _, err := dir.Users.Patch(suspended.Id, &directory.User{Suspended: true}).Do(); err != nil {
		t.Fatal(err)
	}
	deleted := oidcUser(t, dir, "deleted@example.test", false)
	guest, err := dir.Users.CreateGuest(&directory.DirectoryUsersCreateGuestRequest{PrimaryGuestEmail: "guest@external.test"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	if err := dir.Users.Delete(deleted.Id).Do(); err != nil {
		t.Fatal(err)
	}
	verifier := oauth2.GenerateVerifier()
	auth := config.AuthCodeURL("state with space", oidc.Nonce("nonce-value"), oauth2.S256ChallengeOption(verifier))
	status, _, body := oidcRequest(t, http.MethodGet, auth, nil, "", "")
	if status != http.StatusOK || !strings.Contains(body, oidcEmail) || !strings.Contains(body, "<form") ||
		strings.Contains(body, suspended.PrimaryEmail) || strings.Contains(body, archived.PrimaryEmail) || strings.Contains(body, deleted.PrimaryEmail) || strings.Contains(body, guest.PrimaryEmail) {
		t.Fatalf("unexpected account picker: HTTP %d %s", status, body)
	}
	out := oidcRedirect(t, http.MethodPost, auth, url.Values{"user_id": {user.Id}})
	if out.Get("state") != "state with space" || out.Get("app") != "local" || out.Get("code") == "" {
		t.Fatalf("callback lost state, preset query or code: %v", out)
	}
	config.Endpoint.AuthStyle = oauth2.AuthStyleInHeader
	token, err := config.Exchange(t.Context(), out.Get("code"), oauth2.VerifierOption(verifier))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := token.Extra("id_token").(string)
	idToken, err := provider.Verifier(&oidc.Config{ClientID: oidcClientID}).Verify(t.Context(), raw)
	if err != nil {
		t.Fatal(err)
	}
	if idToken.Subject != user.Id || idToken.Nonce != "nonce-value" || idToken.VerifyAccessToken(token.AccessToken) != nil {
		t.Fatalf("invalid ID-token subject, nonce, or access-token hash")
	}
	var claims map[string]any
	if err := idToken.Claims(&claims); err != nil {
		t.Fatal(err)
	}
	if claims["email"] != oidcEmail || claims["email_verified"] != true || claims["hd"] != "example.test" ||
		claims["name"] != "Local User" || claims["given_name"] != "Local" || claims["family_name"] != "User" {
		t.Fatalf("unexpected ID-token claims: %v", claims)
	}
	if _, exists := claims["groups"]; exists {
		t.Fatal("unexpected groups claim")
	}
	info, err := provider.UserInfo(t.Context(), oauth2.StaticTokenSource(token))
	if err != nil || info.Subject != idToken.Subject || info.Email != oidcEmail || !info.EmailVerified {
		t.Fatalf("unexpected userinfo: %+v (%v)", info, err)
	}
	if _, err := dir.Users.Patch(user.Id, &directory.User{Name: &directory.UserName{
		GivenName: "Renamed", FamilyName: "User",
	}}).Do(); err != nil {
		t.Fatal(err)
	}
	info, err = provider.UserInfo(t.Context(), oauth2.StaticTokenSource(token))
	var profile struct {
		Name string
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := info.Claims(&profile); err != nil || profile.Name != "Renamed User" {
		t.Fatalf("UserInfo after rename: %+v (%v)", profile, err)
	}
	if status, _, body := oidcRequest(t, http.MethodGet, test.URL+"/v1/userinfo", nil, "", raw); status != http.StatusUnauthorized {
		t.Fatalf("userinfo accepted ID token: HTTP %d %s", status, body)
	}

	config.Endpoint.AuthStyle = oauth2.AuthStyleInParams
	config.Scopes = []string{"openid"}
	out = oidcRedirect(t, http.MethodGet, config.AuthCodeURL("s", oauth2.SetAuthURLParam("login_hint", user.Id)), nil)
	token, err = config.Exchange(t.Context(), out.Get("code"))
	if err != nil {
		t.Fatal(err)
	}
	info, err = provider.UserInfo(t.Context(), oauth2.StaticTokenSource(token))
	if err != nil || info.Subject != user.Id || info.Email != "" {
		t.Fatalf("openid-only userinfo: %+v (%v)", info, err)
	}
	for _, identity := range []*directory.User{archived, suspended, deleted, guest} {
		out := oidcRedirect(t, http.MethodGet, config.AuthCodeURL("s", oauth2.SetAuthURLParam("login_hint", identity.PrimaryEmail)), nil)
		if out.Get("error") != "access_denied" {
			t.Fatalf("inactive account was accepted: %v", out)
		}
	}
}

func TestOIDCRejectsInvalidRequestsAndConsumesCodeOnce(t *testing.T) {
	test := newOIDCTestServer(t, "")
	dir, _, config := test.setup(t)
	user := oidcUser(t, dir, oidcEmail, false)
	config.Endpoint.AuthStyle = oauth2.AuthStyleInParams
	verifier := oauth2.GenerateVerifier()
	hint := oauth2.SetAuthURLParam("login_hint", oidcEmail)
	pkce := oauth2.S256ChallengeOption(verifier)

	for name, option := range map[string]oauth2.AuthCodeOption{
		"client":   oauth2.SetAuthURLParam("client_id", "unknown"),
		"callback": oauth2.SetAuthURLParam("redirect_uri", "https://example.test/callback"),
	} {
		t.Run(name, func(t *testing.T) {
			status, headers, _ := oidcRequest(t, http.MethodGet, config.AuthCodeURL("state", hint, option), nil, "", "")
			if status != http.StatusBadRequest || headers.Get("Location") != "" {
				t.Fatalf("untrusted callback: HTTP %d, location %q", status, headers.Get("Location"))
			}
		})
	}
	out := oidcRedirect(t, http.MethodGet, config.AuthCodeURL("s", hint, pkce, oauth2.SetAuthURLParam("hd", "other.test")), nil)
	if out.Get("error") != "access_denied" || out.Get("state") != "s" {
		t.Fatalf("foreign hosted domain: %v", out)
	}
	code := oidcRedirect(t, http.MethodGet, config.AuthCodeURL("s", hint, pkce), nil).Get("code")
	wrongSecret := config
	wrongSecret.ClientSecret = "wrong"
	wrongCallback := config
	wrongCallback.RedirectURL = "http://127.0.0.1:8000/another"
	checkExchangeError := func(err error, expected string) {
		t.Helper()
		var failure *oauth2.RetrieveError
		if !errors.As(err, &failure) || failure.ErrorCode != expected {
			t.Fatalf("exchange error %v, want %s", err, expected)
		}
	}
	// Client authentication fails before the code is examined, so it survives.
	_, err := wrongSecret.Exchange(t.Context(), code, oauth2.VerifierOption(verifier))
	checkExchangeError(err, "invalid_client")
	// Another registered client cannot redeem the code and must not spend it.
	otherClient := config
	otherClient.ClientID, otherClient.ClientSecret = oidcClientID+"-other", oidcClientSecret+"-other"
	_, err = otherClient.Exchange(t.Context(), code, oauth2.VerifierOption(verifier))
	checkExchangeError(err, "invalid_grant")
	// A redemption with the wrong callback or verifier spends the code.
	for name, attempt := range map[string]func(string) error{
		"callback": func(code string) error {
			_, err := wrongCallback.Exchange(t.Context(), code, oauth2.VerifierOption(verifier))
			return err
		},
		"verifier": func(code string) error {
			_, err := config.Exchange(t.Context(), code, oauth2.VerifierOption(oauth2.GenerateVerifier()))
			return err
		},
	} {
		spent := oidcRedirect(t, http.MethodGet, config.AuthCodeURL("s", hint, pkce), nil).Get("code")
		checkExchangeError(attempt(spent), "invalid_grant")
		if _, err := config.Exchange(t.Context(), spent, oauth2.VerifierOption(verifier)); err == nil {
			t.Fatalf("code survived a failed %s redemption", name)
		}
	}

	var wg sync.WaitGroup
	var successes atomic.Int32
	for range 2 {
		wg.Go(func() {
			token, err := config.Exchange(t.Context(), code, oauth2.VerifierOption(verifier))
			if err == nil && token != nil {
				successes.Add(1)
			} else {
				var failure *oauth2.RetrieveError
				if !errors.As(err, &failure) || failure.ErrorCode != "invalid_grant" {
					t.Errorf("concurrent exchange: %v", err)
				}
			}
		})
	}
	wg.Wait()
	if successes.Load() != 1 {
		t.Fatalf("one exchange must succeed, got %d", successes.Load())
	}

	code = oidcRedirect(t, http.MethodGet, config.AuthCodeURL("s", hint), nil).Get("code")
	if _, err := dir.Users.Patch(user.Id, &directory.User{Suspended: true}).Do(); err != nil {
		t.Fatal(err)
	}
	_, err = config.Exchange(t.Context(), code)
	checkExchangeError(err, "invalid_grant")
	if status, headers, _ := oidcRequest(t, http.MethodGet, test.URL+"/v1/userinfo", nil, "", "missing"); status != http.StatusUnauthorized || !strings.HasPrefix(headers.Get("WWW-Authenticate"), "Bearer ") {
		t.Fatalf("invalid userinfo bearer: HTTP %d, headers %v", status, headers)
	}
}

func TestOIDCPersistentKeysAndClientsAreOutsideFixtures(t *testing.T) {
	path := filepath.Join(t.TempDir(), "workspace.db")
	test := newOIDCTestServer(t, path)
	dir, _, config := test.setup(t)
	user := oidcUser(t, dir, oidcEmail, false)
	fixtureID, fixtureSecret := "fixture-client", "fixture-secret"
	registration, err := json.Marshal(emulator.ClientRegistration{
		ID: fixtureID, Secret: fixtureSecret, RedirectURIs: []string{oidcCallback},
	})
	if err != nil {
		t.Fatal(err)
	}
	address := test.URL + "/_floci/fixtures/oidc/clients"
	status, _, body := oidcRequest(t, http.MethodPost, address, strings.NewReader(string(registration)), "application/json", "")
	if status != http.StatusCreated || strings.Contains(body, fixtureSecret) {
		t.Fatalf("fixture registration: HTTP %d %s", status, body)
	}
	status, _, _ = oidcRequest(t, http.MethodPost, address, strings.NewReader(string(registration)), "application/json", "")
	if status != http.StatusConflict {
		t.Fatalf("duplicate fixture client: HTTP %d", status)
	}
	status, _, rawState := oidcRequest(t, http.MethodGet, test.URL+"/_floci/state", nil, "", "")
	if status != http.StatusOK || strings.Contains(rawState, fixtureID) || strings.Contains(rawState, fixtureSecret) {
		t.Fatalf("unexpected state fixture export: HTTP %d %s", status, rawState)
	}
	var snapshot map[string]json.RawMessage
	if err := json.Unmarshal([]byte(rawState), &snapshot); err != nil {
		t.Fatal(err)
	}
	for name := range snapshot {
		lower := strings.ToLower(name)
		if strings.Contains(lower, "oidc") || strings.Contains(lower, "signing") || strings.Contains(lower, "client") {
			t.Fatalf("fixture exposed internal auth field %q", name)
		}
	}
	_, _, before := oidcRequest(t, http.MethodGet, test.URL+"/oauth2/v3/certs", nil, "", "")
	code := oidcRedirect(t, http.MethodGet, config.AuthCodeURL("s", oauth2.SetAuthURLParam("login_hint", oidcEmail)), nil).Get("code")
	token, err := config.Exchange(t.Context(), code)
	if err != nil {
		t.Fatal(err)
	}
	rawID, _ := token.Extra("id_token").(string)

	if err := test.closeDB(); err != nil {
		t.Fatal(err)
	}
	test.open(t, path)
	_, provider, config := test.setup(t)
	idToken, err := provider.Verifier(&oidc.Config{ClientID: oidcClientID}).Verify(t.Context(), rawID)
	if err != nil || idToken.Subject != user.Id {
		t.Fatalf("pre-restart ID token verification: %v (%v)", idToken, err)
	}
	if _, err := provider.UserInfo(t.Context(), oauth2.StaticTokenSource(token)); err == nil {
		t.Fatal("access token survived restart")
	}
	snapshot["oidc_signing_key"] = json.RawMessage(`"replacement"`)
	altered, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	status, _, _ = oidcRequest(t, http.MethodPost, test.URL+"/_floci/state?reset=true", strings.NewReader(string(altered)), "application/json", "")
	if status != http.StatusBadRequest {
		t.Fatalf("fixture accepted auth state: HTTP %d", status)
	}
	status, _, body = oidcRequest(t, http.MethodPost, test.URL+"/_floci/state?reset=true", strings.NewReader(rawState), "application/json", "")
	if status != http.StatusOK {
		t.Fatalf("state reset: HTTP %d %s", status, body)
	}
	_, _, after := oidcRequest(t, http.MethodGet, test.URL+"/oauth2/v3/certs", nil, "", "")
	if before == "" || before != after {
		t.Fatal("JWKS changed on restart or fixture reset")
	}
	config.ClientID, config.ClientSecret = fixtureID, fixtureSecret
	code = oidcRedirect(t, http.MethodGet, config.AuthCodeURL("s", oauth2.SetAuthURLParam("login_hint", oidcEmail)), nil).Get("code")
	if _, err := config.Exchange(context.Background(), code); err != nil {
		t.Fatalf("fixture client lost on restart or reset: %v", err)
	}
}

func TestOIDCMigratesSchemaThree(t *testing.T) {
	path := filepath.Join(t.TempDir(), "workspace.db")
	preUpgrade, closeServer := openPersistentTestServer(t, path, "example.test")
	dir, err := directory.NewService(t.Context(), option.WithEndpoint(preUpgrade.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	user := oidcUser(t, dir, oidcEmail, false)
	closeServer()

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec("DROP TABLE oidc_state; DROP TABLE dwd_grants; PRAGMA user_version=3")
	if closeErr := db.Close(); err != nil || closeErr != nil {
		t.Fatalf("prepare v3 database: %v", errors.Join(err, closeErr))
	}

	test := newOIDCTestServer(t, path)
	dir, provider, _ := test.setup(t)
	restored, err := dir.Users.Get(user.Id).Do()
	if err != nil || restored.PrimaryEmail != oidcEmail {
		t.Fatalf("pre-upgrade Directory user was lost: %+v (%v)", restored, err)
	}
	if provider.Endpoint().TokenURL != test.URL+"/token" {
		t.Fatal("OIDC discovery failed after migration")
	}
}

func TestOIDCIsOptIn(t *testing.T) {
	w := httptest.NewRecorder()
	server.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/.well-known/openid-configuration", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("disabled issuer returned HTTP %d", w.Code)
	}
}

func TestOIDCPersistedCallbackRespectsCurrentPolicy(t *testing.T) {
	const remote = "http://app.example.test:8080/callback"
	const loopback = oidcCallback
	t.Setenv("FLOCI_GWS_HTTP_CALLBACK_HOSTS", "app.example.test")
	path := filepath.Join(t.TempDir(), "callbacks.db")
	test := newOIDCTestServer(t, path)
	dir, _, config := test.setup(t)
	oidcUser(t, dir, oidcEmail, false)
	registration, err := json.Marshal(emulator.ClientRegistration{
		ID: "policy-client", Secret: "fixture-test-secret", RedirectURIs: []string{remote, loopback},
	})
	if err != nil {
		t.Fatal(err)
	}
	status, _, body := oidcRequest(t, http.MethodPost, test.URL+"/_floci/fixtures/oidc/clients",
		strings.NewReader(string(registration)), "application/json", "")
	if status != http.StatusCreated {
		t.Fatalf("register: HTTP %d %s", status, body)
	}
	config.ClientID = "policy-client"
	config.RedirectURL = remote
	auth := config.AuthCodeURL("fixture-state", oauth2.SetAuthURLParam("login_hint", oidcEmail))
	status, headers, body := oidcRequest(t, http.MethodGet, auth, nil, "", "")
	location, err := url.Parse(headers.Get("Location"))
	if err != nil || status != http.StatusSeeOther || location.Host != "app.example.test:8080" || location.Query().Get("code") == "" {
		t.Fatalf("configured host was not allowed: HTTP %d %s (%v)", status, body, err)
	}
	if err := test.closeDB(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLOCI_GWS_HTTP_CALLBACK_HOSTS", "")
	test.open(t, path)
	status, headers, body = oidcRequest(t, http.MethodGet, auth, nil, "", "")
	if status != http.StatusBadRequest || headers.Get("Location") != "" {
		t.Fatalf("removed callback was still usable: HTTP %d %s", status, body)
	}
	config.RedirectURL = loopback
	auth = config.AuthCodeURL("fixture-state", oauth2.SetAuthURLParam("login_hint", oidcEmail))
	if code := oidcRedirect(t, http.MethodGet, auth, nil).Get("code"); code == "" {
		t.Fatal("still-allowed callback failed after reopen")
	}
}

func TestOIDCStateImportRevokesEarlierBearers(t *testing.T) {
	test := newOIDCTestServer(t, "")
	dir, provider, config := test.setup(t)
	oidcUser(t, dir, oidcEmail, false)
	signIn := func() *oauth2.Token {
		t.Helper()
		verifier := oauth2.GenerateVerifier()
		code := oidcRedirect(t, http.MethodGet, config.AuthCodeURL("s", oauth2.SetAuthURLParam("login_hint", oidcEmail), oauth2.S256ChallengeOption(verifier)), nil).Get("code")
		token, err := config.Exchange(t.Context(), code, oauth2.VerifierOption(verifier))
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	old := signIn()
	// An unredeemed code from before the import must not redeem after it.
	pendingVerifier := oauth2.GenerateVerifier()
	pending := oidcRedirect(t, http.MethodGet, config.AuthCodeURL("s", oauth2.SetAuthURLParam("login_hint", oidcEmail), oauth2.S256ChallengeOption(pendingVerifier)), nil).Get("code")
	// The import keeps the same user ID and email, so only the state
	// generation distinguishes the old bearer.
	status, _, snapshot := oidcRequest(t, http.MethodGet, test.URL+"/_floci/state", nil, "", "")
	if status != http.StatusOK {
		t.Fatalf("export state: %d", status)
	}
	if status, _, body := oidcRequest(t, http.MethodPost, test.URL+"/_floci/state?reset=true", strings.NewReader(snapshot), "application/json", ""); status != http.StatusOK {
		t.Fatalf("import state: %d %s", status, body)
	}
	if _, err := provider.UserInfo(t.Context(), oauth2.StaticTokenSource(old)); err == nil {
		t.Fatal("UserInfo accepted a bearer issued before the state import")
	}
	_, err := config.Exchange(t.Context(), pending, oauth2.VerifierOption(pendingVerifier))
	var failure *oauth2.RetrieveError
	if !errors.As(err, &failure) || failure.ErrorCode != "invalid_grant" {
		t.Fatalf("code issued before the import: %v", err)
	}
	if _, err := provider.UserInfo(t.Context(), oauth2.StaticTokenSource(signIn())); err != nil {
		t.Fatalf("UserInfo with a bearer issued after the import: %v", err)
	}
}

func TestOIDCReactivationDoesNotReviveCodesOrBearers(t *testing.T) {
	test := newOIDCTestServer(t, "")
	dir, provider, config := test.setup(t)
	user := oidcUser(t, dir, oidcEmail, false)
	hint := oauth2.SetAuthURLParam("login_hint", oidcEmail)
	verifier := oauth2.GenerateVerifier()
	code := oidcRedirect(t, http.MethodGet, config.AuthCodeURL("s", hint, oauth2.S256ChallengeOption(verifier)), nil).Get("code")
	bearerVerifier := oauth2.GenerateVerifier()
	bearer, err := config.Exchange(t.Context(), oidcRedirect(t, http.MethodGet, config.AuthCodeURL("s", hint, oauth2.S256ChallengeOption(bearerVerifier)), nil).Get("code"), oauth2.VerifierOption(bearerVerifier))
	if err != nil {
		t.Fatal(err)
	}
	// Suspend and reactivate without presenting either credential in between.
	for _, suspended := range []bool{true, false} {
		if _, err := dir.Users.Patch(user.Id, &directory.User{Suspended: suspended, ForceSendFields: []string{"Suspended"}}).Do(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := provider.UserInfo(t.Context(), oauth2.StaticTokenSource(bearer)); err == nil {
		t.Fatal("UserInfo accepted a bearer issued before suspension")
	}
	_, err = config.Exchange(t.Context(), code, oauth2.VerifierOption(verifier))
	var failure *oauth2.RetrieveError
	if !errors.As(err, &failure) || failure.ErrorCode != "invalid_grant" {
		t.Fatalf("code issued before suspension: %v", err)
	}
}
