package dwd

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

type subjectStore struct{ subject Subject }

func (s subjectStore) DWDSubject(string) (Subject, bool)            { return s.subject, true }
func (subjectStore) LoadDWDGrants(context.Context) ([]Grant, error) { return nil, nil }
func (subjectStore) SaveDWDGrant(context.Context, Grant) error      { return nil }
func (subjectStore) DeleteDWDGrant(context.Context, string) error   { return nil }

func TestNearExpiryReplayRenewsOrReturnsCachedBearerAtQuota(t *testing.T) {
	now := time.Now()
	subject := Subject{ID: "1", Email: "user@example.test"}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	grant, err := validateGrant(Grant{ClientID: "123", ServiceAccount: "sa@example.iam.gserviceaccount.com", KeyID: "k",
		PublicKey: string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})), Scopes: []string{"https://www.googleapis.com/auth/spreadsheets"}})
	if err != nil {
		t.Fatal(err)
	}
	const audience = "http://floci-gws:4590/token"
	a := &Authority{store: subjectStore{subject}, tokenURL: audience, now: func() time.Time { return now },
		grants: map[string]registeredGrant{}, accounts: map[string]string{},
		tokens: make(map[[32]byte]accessToken), exchanged: make(map[[32]byte]exchangedAssertion)}
	a.setGrant(grant)
	signer, _ := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithHeader("kid", "k").WithType("JWT"))
	assertion, err := jwt.Signed(signer).Claims(map[string]any{
		"iss": grant.ServiceAccount, "sub": subject.Email, "aud": audience, "scope": grant.Scopes[0],
		"iat": now.Add(-time.Minute).Unix(), "exp": now.Add(59 * time.Minute).Unix(),
	}).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	exchange := func() (int, string) {
		form := url.Values{"grant_type": {grantType}, "assertion": {assertion}}
		r := httptest.NewRequest(http.MethodPost, "/token", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		_ = r.ParseForm()
		w := httptest.NewRecorder()
		a.exchange(w, r)
		var body struct {
			AccessToken string `json:"access_token"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		return w.Code, body.AccessToken
	}
	code, first := exchange()
	if code != http.StatusOK {
		t.Fatalf("first exchange: %d", code)
	}
	setNearExpiry := func(bearer string) {
		hash := sha256.Sum256([]byte(bearer))
		cached := a.tokens[hash]
		cached.Expires = now.Add(30 * time.Second)
		a.tokens[hash] = cached
	}
	setNearExpiry(first)
	code, renewed := exchange()
	if code != http.StatusOK || renewed == "" || renewed == first {
		t.Fatalf("near-expiry replay did not renew the bearer: status %d", code)
	}
	if _, live := a.tokens[sha256.Sum256([]byte(first))]; !live {
		t.Fatal("renewal revoked the original bearer")
	}
	setNearExpiry(renewed)
	for i := len(a.tokens); i < maxTokensPerGrant; i++ {
		a.tokens[sha256.Sum256([]byte(fmt.Sprint("filler", i)))] = accessToken{ClientID: grant.ClientID, SubjectID: subject.ID, PrimaryEmail: subject.Email, Expires: now.Add(time.Hour)}
	}
	if code, got := exchange(); code != http.StatusOK || got != renewed {
		t.Fatalf("replay at quota = %d %q, want the cached bearer", code, got)
	}
}
