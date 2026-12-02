package server_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/misfitdev/floci-gws/internal/dwd"
	oidcserver "github.com/misfitdev/floci-gws/internal/oidc"
	"github.com/misfitdev/floci-gws/internal/server"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/jws"
	"golang.org/x/oauth2/jwt"
	datatransfer "google.golang.org/api/admin/datatransfer/v1"
	directory "google.golang.org/api/admin/directory/v1"
	reports "google.golang.org/api/admin/reports/v1"
	"google.golang.org/api/cloudidentity/v1"
	"google.golang.org/api/googleapi"
	groupssettings "google.golang.org/api/groupssettings/v1"
	"google.golang.org/api/option"
	"google.golang.org/api/sheets/v4"
)

const (
	dwdAdminSecret = "local-dwd-test-admin-token-only"
	dwdService     = "local-dwd@example.iam.gserviceaccount.com"
	dwdClientID    = "102030405060"
	dwdAdminEmail  = "workspace-admin@example.test"
	dwdStaffEmail  = "staff@example.test"
	dwdGroupEmail  = "dwd-group@example.test"
	dwdGrantPath   = "/_floci/dwd/grants/" + dwdClientID
	dwdGrantType   = "urn:ietf:params:oauth:grant-type:jwt-bearer"
)

var dwdScopes = []string{
	directory.AdminDirectoryUserScope, directory.AdminDirectoryGroupScope, directory.AdminDirectoryGroupReadonlyScope,
	directory.AdminDirectoryGroupMemberScope, reports.AdminReportsAuditReadonlyScope, sheets.SpreadsheetsScope,
	sheets.SpreadsheetsReadonlyScope, datatransfer.AdminDatatransferReadonlyScope,
	groupssettings.AppsGroupsSettingsScope, cloudidentity.CloudIdentityGroupsReadonlyScope,
}

type dwdServer struct {
	t        *testing.T
	base     string
	control  string
	audience string
}

func openDWDTest(t *testing.T, path string, withOIDC bool) (dwdServer, func()) {
	t.Helper()
	srv := httptest.NewUnstartedServer(nil)
	base := "http://" + srv.Listener.Addr().String()
	var cfg server.OIDCConfig
	if withOIDC {
		cfg = server.OIDCConfig{Issuer: base, Clients: []oidcserver.ClientRegistration{{
			ID: oidcClientID, Secret: oidcClientSecret, RedirectURIs: []string{oidcCallback},
		}}}
	}
	api, closeStore, err := server.OpenWithAuth(t.Context(), "example.test", path, cfg,
		&dwd.Config{TokenURL: base + "/token", AdminToken: dwdAdminSecret})
	if err != nil {
		srv.Close()
		t.Fatal(err)
	}
	srv.Config.Handler = api
	srv.Start()
	return dwdServer{t: t, base: base, control: dwdAdminSecret}, func() {
		srv.Close()
		if err := closeStore(); err != nil {
			t.Error(err)
		}
	}
}

func newDWDKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func grantFor(t *testing.T, key *rsa.PrivateKey) dwd.Grant {
	t.Helper()
	public, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return dwd.Grant{
		ClientID: dwdClientID, ServiceAccount: dwdService, KeyID: "workspace-test-key",
		PublicKey: string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public})),
		Scopes:    dwdScopes,
	}
}

func (d dwdServer) write(method, path, credential string, input any, want int) []byte {
	d.t.Helper()
	var reader io.Reader
	if input != nil {
		body, err := json.Marshal(input)
		if err != nil {
			d.t.Fatal(err)
		}
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(d.t.Context(), method, d.base+path, reader)
	if err != nil {
		d.t.Fatal(err)
	}
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if credential != "" {
		req.Header.Set("Authorization", "Bearer "+credential)
	}
	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(req)
	if err != nil {
		d.t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != want {
		d.t.Fatalf("%s %s returned %d, want %d: %s (%v)", method, path, response.StatusCode, want, body, err)
	}
	return body
}

func (d dwdServer) seedAdmin() {
	d.t.Helper()
	d.write(http.MethodPost, "/_floci/fixtures/dwd/admins", d.control, &directory.User{
		PrimaryEmail: dwdAdminEmail, Password: "test-only-password",
		Name: &directory.UserName{GivenName: "Workspace", FamilyName: "Administrator"},
	}, http.StatusCreated)
}

func (d dwdServer) tokenConfig(key *rsa.PrivateKey, subject string, scopes ...string) jwt.Config {
	private := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	return jwt.Config{Email: dwdService, PrivateKey: private, PrivateKeyID: "workspace-test-key",
		TokenURL: d.base + "/token", Audience: d.audience, Subject: subject, Scopes: scopes}
}

func (d dwdServer) token(key *rsa.PrivateKey, subject string, scopes ...string) string {
	d.t.Helper()
	conf := d.tokenConfig(key, subject, scopes...)
	token, err := conf.TokenSource(d.t.Context()).Token()
	if err != nil {
		d.t.Fatal(err)
	}
	if !strings.HasPrefix(token.AccessToken, "fgws-dwd-") || !token.Expiry.After(time.Now()) {
		d.t.Fatal("invalid delegated token response")
	}
	return token.AccessToken
}

func (d dwdServer) options(token string) []option.ClientOption {
	tokenSource := oauth2.StaticTokenSource(&oauth2.Token{AccessToken: token})
	return []option.ClientOption{option.WithEndpoint(d.base + "/"), option.WithTokenSource(tokenSource)}
}

func (d dwdServer) directory(token string) *directory.Service {
	d.t.Helper()
	client, err := directory.NewService(d.t.Context(), d.options(token)...)
	if err != nil {
		d.t.Fatal(err)
	}
	return client
}

func checkDWDStatus(t *testing.T, err error, status int) {
	t.Helper()
	var apiError *googleapi.Error
	if !errors.As(err, &apiError) || apiError.Code != status {
		t.Fatalf("expected SDK HTTP %d, got %v", status, err)
	}
}

func checkExchangeError(t *testing.T, err error, code string) {
	t.Helper()
	var failure *oauth2.RetrieveError
	if !errors.As(err, &failure) {
		t.Fatalf("expected OAuth exchange failure %s, got %v", code, err)
	}
	var response map[string]string
	if json.Unmarshal(failure.Body, &response) != nil || response["error"] != code {
		t.Fatalf("expected OAuth error %s, got %s", code, failure.Body)
	}
}

func TestDWDOfficialClients(t *testing.T) {
	d, closeServer := openDWDTest(t, filepath.Join(t.TempDir(), "workspace.db"), false)
	defer closeServer()
	key := newDWDKey(t)
	d.write(http.MethodGet, "/healthz", "", nil, http.StatusOK)
	d.write(http.MethodGet, "/_floci/state", "", nil, http.StatusUnauthorized)
	d.write(http.MethodPut, dwdGrantPath, "", grantFor(t, key), http.StatusUnauthorized)
	d.write(http.MethodGet, "/admin/directory/v1/groups", "", nil, http.StatusUnauthorized)
	_, err := d.directory(d.control).Groups.List().Customer("my_customer").Do()
	checkDWDStatus(t, err, http.StatusUnauthorized)

	d.seedAdmin()
	d.write(http.MethodPut, dwdGrantPath, d.control, grantFor(t, key), http.StatusOK)
	adminToken := d.token(key, dwdAdminEmail, dwdScopes...)
	admin := d.directory(adminToken)
	created, err := admin.Users.Insert(&directory.User{
		PrimaryEmail: dwdStaffEmail, Password: "test-only-password",
		Name: &directory.UserName{GivenName: "Staff", FamilyName: "Member"},
	}).Do()
	if err != nil {
		t.Fatal(err)
	}
	group, err := admin.Groups.Insert(&directory.Group{Email: dwdGroupEmail, Name: "Delegated Group"}).Do()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = admin.Members.Insert(group.Id, &directory.Member{Email: dwdStaffEmail, Role: "MEMBER"}).Do(); err != nil {
		t.Fatal(err)
	}

	report, err := reports.NewService(t.Context(), d.options(adminToken)...)
	if err != nil {
		t.Fatal(err)
	}
	activities, err := report.Activities.List("all", "admin").EventName("CREATE_GROUP").Do()
	if err != nil || len(activities.Items) != 1 {
		t.Fatalf("Reports did not show the accepted group creation: %+v (%v)", activities, err)
	}
	settings, err := groupssettings.NewService(t.Context(), option.WithEndpoint(d.base+"/groups/v1/groups/"),
		option.WithTokenSource(oauth2.StaticTokenSource(&oauth2.Token{AccessToken: adminToken})))
	if err != nil {
		t.Fatal(err)
	}
	if result, err := settings.Groups.Get(group.Email).Do(); err != nil || result.Email != group.Email {
		t.Fatalf("Groups Settings SDK: %+v (%v)", result, err)
	}
	identity, err := cloudidentity.NewService(t.Context(), d.options(adminToken)...)
	if err != nil {
		t.Fatal(err)
	}
	if result, err := identity.Groups.Get("groups/" + group.Id).Do(); err != nil || result.GroupKey.Id != group.Email {
		t.Fatalf("Cloud Identity SDK: %+v (%v)", result, err)
	}
	transfer, err := datatransfer.NewService(t.Context(), d.options(adminToken)...)
	if err != nil {
		t.Fatal(err)
	}
	if result, err := transfer.Applications.List().Do(); err != nil || len(result.Applications) != 2 {
		t.Fatalf("Data Transfer SDK: %+v (%v)", result, err)
	}

	staffToken := d.token(key, dwdStaffEmail, directory.AdminDirectoryGroupScope, sheets.SpreadsheetsScope)
	staffSheets, err := sheets.NewService(t.Context(), d.options(staffToken)...)
	if err != nil {
		t.Fatal(err)
	}
	sheet, err := staffSheets.Spreadsheets.Create(&sheets.Spreadsheet{Properties: &sheets.SpreadsheetProperties{Title: "Delegated Sheet"}}).Do()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = staffSheets.Spreadsheets.Values.Update(sheet.SpreadsheetId, "Sheet1!A1", &sheets.ValueRange{Values: [][]any{{"dwd"}}}).ValueInputOption("RAW").Do(); err != nil {
		t.Fatal(err)
	}
	ro := d.directory(d.token(key, dwdAdminEmail, directory.AdminDirectoryGroupReadonlyScope))
	list, err := ro.Groups.List().UserKey(created.Id).Do()
	if err != nil || len(list.Groups) != 1 || list.Groups[0].Id != group.Id {
		t.Fatalf("read-only Directory group lookup: %+v (%v)", list, err)
	}
	readSheets, err := sheets.NewService(t.Context(), d.options(d.token(key, dwdAdminEmail, sheets.SpreadsheetsReadonlyScope))...)
	if err != nil {
		t.Fatal(err)
	}
	values, err := readSheets.Spreadsheets.Values.Get(sheet.SpreadsheetId, "Sheet1!A1").Do()
	if err != nil || len(values.Values) != 1 || len(values.Values[0]) != 1 || values.Values[0][0] != "dwd" {
		t.Fatalf("read-only Sheets values: %+v (%v)", values, err)
	}

	before := d.write(http.MethodGet, "/_floci/state", d.control, nil, http.StatusOK)
	_, err = ro.Groups.Insert(&directory.Group{Email: "denied@example.test", Name: "Denied"}).Do()
	checkDWDStatus(t, err, http.StatusForbidden)
	_, err = d.directory(staffToken).Groups.Insert(&directory.Group{Email: "denied@example.test", Name: "Denied"}).Do()
	checkDWDStatus(t, err, http.StatusForbidden)
	_, err = readSheets.Spreadsheets.Values.Update(sheet.SpreadsheetId, "Sheet1!A1", &sheets.ValueRange{Values: [][]any{{"denied"}}}).ValueInputOption("RAW").Do()
	checkDWDStatus(t, err, http.StatusForbidden)
	d.write(http.MethodPost, "/_floci/state?reset=true", staffToken, map[string]any{}, http.StatusUnauthorized)
	d.write(http.MethodGet, "/_floci/fixtures/drive/files", staffToken, nil, http.StatusUnauthorized)
	wrongWatchScope := d.token(key, dwdAdminEmail, directory.AdminDirectoryGroupReadonlyScope)
	d.write(http.MethodPost, "/admin/reports/v1/activity/users/all/applications/admin/watch", wrongWatchScope,
		map[string]any{"id": "denied", "type": "web_hook", "address": "http://127.0.0.1:1"}, http.StatusForbidden)
	d.write(http.MethodGet, "/v1/groups", adminToken, nil, http.StatusNotImplemented)
	after := d.write(http.MethodGet, "/_floci/state", d.control, nil, http.StatusOK)
	if !bytes.Equal(before, after) {
		t.Fatal("a rejected mutation changed Workspace state, audit activities, or watches")
	}

	if _, err := admin.Users.Patch(created.Id, &directory.User{Suspended: true}).Do(); err != nil {
		t.Fatal(err)
	}
	_, err = staffSheets.Spreadsheets.Get(sheet.SpreadsheetId).Do()
	checkDWDStatus(t, err, http.StatusUnauthorized)
	if err := admin.Users.MakeAdmin(dwdAdminEmail, &directory.UserMakeAdmin{Status: false, ForceSendFields: []string{"Status"}}).Do(); err != nil {
		t.Fatal(err)
	}
	_, err = admin.Groups.Get(group.Id).Do()
	checkDWDStatus(t, err, http.StatusForbidden)
}

func TestDWDAssertionValidation(t *testing.T) {
	d, closeServer := openDWDTest(t, "", false)
	defer closeServer()
	d.seedAdmin()
	key := newDWDKey(t)
	c := d.tokenConfig(key, dwdAdminEmail, directory.AdminDirectoryGroupScope)
	_, err := c.TokenSource(t.Context()).Token()
	checkExchangeError(t, err, "unauthorized_client")

	grant := grantFor(t, key)
	grant.Scopes = []string{directory.AdminDirectoryGroupScope}
	d.write(http.MethodPut, dwdGrantPath, d.control, grant, http.StatusOK)
	untrustedKey := newDWDKey(t)
	for _, tc := range []struct {
		name, result string
		mutate       func(*jwt.Config)
	}{
		{"signature", "invalid_grant", func(c *jwt.Config) {
			c.PrivateKey = pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(untrustedKey)})
		}},
		{"key ID", "invalid_grant", func(c *jwt.Config) { c.PrivateKeyID = "wrong" }},
		{"audience", "invalid_grant", func(c *jwt.Config) { c.Audience = "https://oauth2.googleapis.com/token" }},
		{"missing subject", "invalid_grant", func(c *jwt.Config) { c.Subject = "" }},
		{"foreign subject", "invalid_grant", func(c *jwt.Config) { c.Subject = "admin@outside.test" }},
		{"ungranted scope", "unauthorized_client", func(c *jwt.Config) { c.Scopes = []string{directory.AdminDirectoryGroupReadonlyScope} }},
		{"unsupported scope", "invalid_scope", func(c *jwt.Config) { c.Scopes = []string{"https://www.googleapis.com/auth/cloud-platform"} }},
		{"excess expiry", "invalid_grant", func(c *jwt.Config) { c.Expires = 2 * time.Hour }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := c
			tc.mutate(&cfg)
			_, err := cfg.TokenSource(t.Context()).Token()
			checkExchangeError(t, err, tc.result)
		})
	}
	for _, tc := range []struct {
		name string
		iat  time.Time
		exp  time.Time
	}{
		{"expired", time.Now().Add(-5 * time.Minute), time.Now().Add(-time.Minute)},
		{"future", time.Now().Add(5 * time.Minute), time.Now().Add(10 * time.Minute)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			signed, err := jws.Encode(&jws.Header{Algorithm: "RS256", Typ: "JWT", KeyID: c.PrivateKeyID}, &jws.ClaimSet{
				Iss: c.Email, Sub: c.Subject, Aud: c.TokenURL, Scope: c.Scopes[0], Iat: tc.iat.Unix(), Exp: tc.exp.Unix(),
			}, key)
			if err != nil {
				t.Fatal(err)
			}
			status, _, raw := oidcRequest(t, http.MethodPost, c.TokenURL,
				strings.NewReader(url.Values{"grant_type": {dwdGrantType}, "assertion": {signed}}.Encode()),
				"application/x-www-form-urlencoded", "")
			if status != http.StatusBadRequest || !strings.Contains(raw, "invalid_grant") {
				t.Fatalf("timed assertion: HTTP %d %s", status, raw)
			}
		})
	}
}

func TestDWDGrantDurabilityAndRevocation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "workspace.db")
	d, closeServer := openDWDTest(t, path, false)
	d.seedAdmin()
	key := newDWDKey(t)
	grant := grantFor(t, key)
	d.write(http.MethodPut, dwdGrantPath, d.control, grant, http.StatusOK)
	old := d.token(key, dwdAdminEmail, directory.AdminDirectoryGroupScope)
	unusable := *key
	unusable.PublicKey.N = new(big.Int).SetBit(key.N, 0, 0)
	d.write(http.MethodPut, dwdGrantPath, d.control, grantFor(t, &unusable), http.StatusBadRequest)
	d.write(http.MethodGet, "/admin/directory/v1/groups?customer=my_customer", old, nil, http.StatusOK)
	d.write(http.MethodPut, dwdGrantPath, d.control, grant, http.StatusOK)
	d.write(http.MethodGet, "/admin/directory/v1/groups?customer=my_customer", old, nil, http.StatusOK)
	d.write(http.MethodDelete, dwdGrantPath, d.control, nil, http.StatusNoContent)
	d.write(http.MethodGet, "/admin/directory/v1/groups", old, nil, http.StatusUnauthorized)
	d.write(http.MethodPut, dwdGrantPath, d.control, grant, http.StatusOK)
	d.write(http.MethodGet, "/admin/directory/v1/groups", old, nil, http.StatusUnauthorized)
	beforeRestart := d.token(key, dwdAdminEmail, directory.AdminDirectoryGroupScope)
	state := d.write(http.MethodGet, "/_floci/state", d.control, nil, http.StatusOK)
	if bytes.Contains(state, []byte(dwdService)) || bytes.Contains(state, []byte(dwdClientID)) {
		t.Fatal("DWD grant appeared in Workspace fixture export")
	}
	closeServer()

	d, closeServer = openDWDTest(t, path, false)
	d.write(http.MethodGet, dwdGrantPath, d.control, nil, http.StatusOK)
	d.write(http.MethodGet, "/admin/directory/v1/groups", beforeRestart, nil, http.StatusUnauthorized)
	refreshed := d.token(key, dwdAdminEmail, directory.AdminDirectoryGroupScope)
	d.write(http.MethodGet, "/admin/directory/v1/groups?customer=my_customer", refreshed, nil, http.StatusOK)
	replacement := grant
	replacement.Scopes = []string{directory.AdminDirectoryGroupReadonlyScope}
	d.write(http.MethodPut, dwdGrantPath, d.control, replacement, http.StatusOK)
	d.write(http.MethodGet, "/admin/directory/v1/groups", refreshed, nil, http.StatusUnauthorized)
	d.write(http.MethodDelete, dwdGrantPath, d.control, nil, http.StatusNoContent)
	closeServer()

	d, closeServer = openDWDTest(t, path, false)
	defer closeServer()
	d.write(http.MethodGet, dwdGrantPath, d.control, nil, http.StatusNotFound)
	cfg := d.tokenConfig(key, dwdAdminEmail, directory.AdminDirectoryGroupReadonlyScope)
	_, err := cfg.TokenSource(t.Context()).Token()
	checkExchangeError(t, err, "unauthorized_client")
}

func TestDWDCoexistsWithOIDC(t *testing.T) {
	d, closeServer := openDWDTest(t, "", true)
	defer closeServer()
	d.seedAdmin()
	key := newDWDKey(t)
	d.write(http.MethodPut, dwdGrantPath, d.control, grantFor(t, key), http.StatusOK)
	dwdToken := d.token(key, dwdAdminEmail, directory.AdminDirectoryGroupScope)
	provider, err := oidc.NewProvider(t.Context(), d.base)
	if err != nil {
		t.Fatal(err)
	}
	client := oauth2.Config{ClientID: oidcClientID, ClientSecret: oidcClientSecret, Endpoint: provider.Endpoint(),
		RedirectURL: oidcCallback, Scopes: []string{"openid", "email"}}
	out := oidcRedirect(t, http.MethodGet, client.AuthCodeURL("state", oauth2.SetAuthURLParam("login_hint", dwdAdminEmail)), nil)
	signIn, err := client.Exchange(t.Context(), out.Get("code"))
	if err != nil {
		t.Fatal(err)
	}
	d.write(http.MethodGet, "/v1/userinfo", signIn.AccessToken, nil, http.StatusOK)
	d.write(http.MethodGet, "/v1/userinfo", dwdToken, nil, http.StatusUnauthorized)
	d.write(http.MethodGet, "/admin/directory/v1/groups", signIn.AccessToken, nil, http.StatusUnauthorized)
	d.write(http.MethodGet, "/admin/directory/v1/groups?customer=my_customer", dwdToken, nil, http.StatusOK)
	d.write(http.MethodPost, "/_floci/fixtures/oidc/clients", signIn.AccessToken, map[string]any{}, http.StatusUnauthorized)
}

func TestDWDRejectsIncompleteConfig(t *testing.T) {
	for _, cfg := range []*dwd.Config{{}, {TokenURL: "http://127.0.0.1/token"}, {TokenURL: "http://127.0.0.1/other", AdminToken: dwdAdminSecret}} {
		if _, _, err := server.OpenWithAuth(context.Background(), "example.test", "", server.OIDCConfig{}, cfg); err == nil {
			t.Fatal("invalid enforcement configuration started")
		}
	}
}

func TestDWDAssertionReplayReturnsSameBearerWithoutUsingQuota(t *testing.T) {
	d, closeServer := openDWDTest(t, "", false)
	defer closeServer()
	d.seedAdmin()
	key := newDWDKey(t)
	grant := grantFor(t, key)
	grant.Scopes = []string{directory.AdminDirectoryGroupScope}
	d.write(http.MethodPut, dwdGrantPath, d.control, grant, http.StatusOK)
	c := d.tokenConfig(key, dwdAdminEmail, directory.AdminDirectoryGroupScope)
	assertion := func(iat time.Time) string {
		signed, err := jws.Encode(&jws.Header{Algorithm: "RS256", Typ: "JWT", KeyID: c.PrivateKeyID}, &jws.ClaimSet{
			Iss: c.Email, Sub: c.Subject, Aud: c.TokenURL, Scope: c.Scopes[0], Iat: iat.Unix(), Exp: iat.Add(time.Hour).Unix(),
		}, key)
		if err != nil {
			t.Fatal(err)
		}
		return signed
	}
	exchange := func(signed string) (int, map[string]any) {
		status, _, raw := oidcRequest(t, http.MethodPost, c.TokenURL,
			strings.NewReader(url.Values{"grant_type": {dwdGrantType}, "assertion": {signed}}.Encode()),
			"application/x-www-form-urlencoded", "")
		var body map[string]any
		_ = json.Unmarshal([]byte(raw), &body)
		return status, body
	}
	// Distinct iat values keep the fresh assertion's bytes different even if
	// the replays below take less than a second.
	base := time.Now()
	replayed := assertion(base)
	status, first := exchange(replayed)
	if status != http.StatusOK || first["access_token"] == nil {
		t.Fatalf("first exchange: %d %v", status, first)
	}
	// More replays than the per-grant quota must not consume it.
	for i := range 600 {
		status, again := exchange(replayed)
		if status != http.StatusOK || again["access_token"] != first["access_token"] {
			t.Fatalf("replay %d: %d %v", i, status, again)
		}
	}
	status, fresh := exchange(assertion(base.Add(-time.Second)))
	if status != http.StatusOK || fresh["access_token"] == first["access_token"] {
		t.Fatalf("fresh assertion after replays: %d %v", status, fresh)
	}
	if _, err := d.directory(first["access_token"].(string)).Groups.List().Customer("my_customer").Do(); err != nil {
		t.Fatalf("replayed bearer unusable: %v", err)
	}

	// Revocation removes the bearer; a replay then gets nothing usable.
	d.write(http.MethodDelete, dwdGrantPath, d.control, nil, http.StatusNoContent)
	if status, body := exchange(replayed); status == http.StatusOK {
		t.Fatalf("replay after revocation succeeded: %v", body)
	}
	_, err := d.directory(first["access_token"].(string)).Groups.List().Customer("my_customer").Do()
	checkDWDStatus(t, err, http.StatusUnauthorized)
	d.write(http.MethodPut, dwdGrantPath, d.control, grant, http.StatusOK)
	status, regranted := exchange(replayed)
	if status != http.StatusOK || regranted["access_token"] == first["access_token"] {
		t.Fatalf("replay after re-grant reused a revoked bearer: %d %v", status, regranted)
	}
}

func TestDWDReactivatedSubjectDoesNotReviveOldBearer(t *testing.T) {
	d, closeServer := openDWDTest(t, filepath.Join(t.TempDir(), "workspace.db"), false)
	defer closeServer()
	d.seedAdmin()
	key := newDWDKey(t)
	d.write(http.MethodPut, dwdGrantPath, d.control, grantFor(t, key), http.StatusOK)
	admin := d.directory(d.token(key, dwdAdminEmail, dwdScopes...))
	staff, err := admin.Users.Insert(&directory.User{
		PrimaryEmail: dwdStaffEmail, Password: "test-only-password",
		Name: &directory.UserName{GivenName: "Staff", FamilyName: "Member"},
	}).Do()
	if err != nil {
		t.Fatal(err)
	}
	c := d.tokenConfig(key, dwdStaffEmail, sheets.SpreadsheetsScope)
	staffAssertion := func() string {
		now := time.Now()
		signed, err := jws.Encode(&jws.Header{Algorithm: "RS256", Typ: "JWT", KeyID: c.PrivateKeyID}, &jws.ClaimSet{
			Iss: c.Email, Sub: c.Subject, Aud: c.TokenURL, Scope: c.Scopes[0], Iat: now.Unix(), Exp: now.Add(time.Hour).Unix(),
		}, key)
		if err != nil {
			t.Fatal(err)
		}
		return signed
	}
	exchangeStaff := func(signed string) string {
		status, _, raw := oidcRequest(t, http.MethodPost, c.TokenURL,
			strings.NewReader(url.Values{"grant_type": {dwdGrantType}, "assertion": {signed}}.Encode()),
			"application/x-www-form-urlencoded", "")
		var body map[string]any
		if status != http.StatusOK || json.Unmarshal([]byte(raw), &body) != nil {
			t.Fatalf("staff exchange: %d %s", status, raw)
		}
		return body["access_token"].(string)
	}
	// Sheets create needs no administrator role, so it isolates token validity.
	createSheet := func(token string) error {
		api, err := sheets.NewService(t.Context(), d.options(token)...)
		if err != nil {
			t.Fatal(err)
		}
		_, err = api.Spreadsheets.Create(&sheets.Spreadsheet{}).Do()
		return err
	}
	for _, tc := range []struct {
		name               string
		deactivate, revive *directory.User
	}{
		{"suspend", &directory.User{Suspended: true}, &directory.User{Suspended: false, ForceSendFields: []string{"Suspended"}}},
		{"archive", &directory.User{Archived: true}, &directory.User{Archived: false, ForceSendFields: []string{"Archived"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			signed := staffAssertion()
			old := exchangeStaff(signed)
			if err := createSheet(old); err != nil {
				t.Fatalf("token before %s: %v", tc.name, err)
			}
			if _, err := admin.Users.Patch(staff.Id, tc.deactivate).Do(); err != nil {
				t.Fatal(err)
			}
			// Reactivate before the old bearer is presented again.
			if _, err := admin.Users.Patch(staff.Id, tc.revive).Do(); err != nil {
				t.Fatal(err)
			}
			// Replay before presenting the old bearer: presenting it would
			// remove it and hide a stale replay cache.
			replayed := exchangeStaff(signed)
			if replayed == old {
				t.Fatalf("replay after %s returned the invalidated bearer", tc.name)
			}
			checkDWDStatus(t, createSheet(old), http.StatusUnauthorized)
			if err := createSheet(replayed); err != nil {
				t.Fatalf("replayed token after %s: %v", tc.name, err)
			}
		})
	}
}

func TestDWDStateImportDoesNotReviveRevokedBearer(t *testing.T) {
	d, closeServer := openDWDTest(t, filepath.Join(t.TempDir(), "workspace.db"), false)
	defer closeServer()
	d.seedAdmin()
	key := newDWDKey(t)
	d.write(http.MethodPut, dwdGrantPath, d.control, grantFor(t, key), http.StatusOK)
	admin := d.directory(d.token(key, dwdAdminEmail, dwdScopes...))
	staff, err := admin.Users.Insert(&directory.User{
		PrimaryEmail: dwdStaffEmail, Password: "test-only-password",
		Name: &directory.UserName{GivenName: "Staff", FamilyName: "Member"},
	}).Do()
	if err != nil {
		t.Fatal(err)
	}
	old := d.token(key, dwdStaffEmail, sheets.SpreadsheetsScope)
	snapshot := d.write(http.MethodGet, "/_floci/state", d.control, nil, http.StatusOK)
	if _, err := admin.Users.Patch(staff.Id, &directory.User{Suspended: true}).Do(); err != nil {
		t.Fatal(err)
	}
	// Restoring the pre-suspension snapshot rewinds the subject's state but
	// must not revive the bearer issued before it.
	var restored map[string]any
	if err := json.Unmarshal(snapshot, &restored); err != nil {
		t.Fatal(err)
	}
	d.write(http.MethodPost, "/_floci/state?reset=true", d.control, restored, http.StatusOK)
	api, err := sheets.NewService(t.Context(), d.options(old)...)
	if err != nil {
		t.Fatal(err)
	}
	_, err = api.Spreadsheets.Create(&sheets.Spreadsheet{}).Do()
	checkDWDStatus(t, err, http.StatusUnauthorized)
	fresh, err := sheets.NewService(t.Context(), d.options(d.token(key, dwdStaffEmail, sheets.SpreadsheetsScope))...)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fresh.Spreadsheets.Create(&sheets.Spreadsheet{}).Do(); err != nil {
		t.Fatalf("fresh bearer after import: %v", err)
	}
}
