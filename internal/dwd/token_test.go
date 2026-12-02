package dwd

import (
	"context"
	"crypto/sha256"
	"testing"
	"time"

	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
)

type subjectStore struct{ subject Subject }

func (s subjectStore) DWDSubject(string) (Subject, bool)            { return s.subject, true }
func (subjectStore) LoadDWDGrants(context.Context) ([]Grant, error) { return nil, nil }
func (subjectStore) SaveDWDGrant(context.Context, Grant) error      { return nil }
func (subjectStore) DeleteDWDGrant(context.Context, string) error   { return nil }

func TestReissueRenewsNearExpiryWithoutRevoking(t *testing.T) {
	now := time.Now()
	subject := Subject{ID: "1", Email: "user@example.test"}
	a := &Authority{store: subjectStore{subject}, now: func() time.Time { return now },
		tokens: make(map[[32]byte]accessToken), exchanged: make(map[[32]byte]exchangedAssertion)}
	bearer, ok := a.issue(subject, "client", []string{"scope"}, now.Add(-tokenTTL+30*time.Second))
	if !ok {
		t.Fatal("issue failed")
	}
	key := sha256.Sum256([]byte("assertion"))
	a.exchanged[key] = exchangedAssertion{bearer: bearer, tokenHash: sha256.Sum256([]byte(bearer))}
	got, _, renew := a.reissue(key, now)
	if !renew || got != bearer {
		t.Fatalf("near-expiry reissue = %q renew=%v, want fallback bearer and renew", got, renew)
	}
	if _, live := a.tokens[sha256.Sum256([]byte(bearer))]; !live {
		t.Fatal("renewal revoked a still-valid bearer")
	}
	fresh, _ := a.issue(subject, "client", []string{"scope"}, now)
	a.exchanged[key] = exchangedAssertion{bearer: fresh, tokenHash: sha256.Sum256([]byte(fresh))}
	if got, expires, renew := a.reissue(key, now); renew || got != fresh || expires.Sub(now) < minReissueLifetime {
		t.Fatalf("reissue of a fresh bearer = %q %v renew=%v", got, expires, renew)
	}
}

func TestNearExpiryReplayAtQuotaReturnsCachedBearer(t *testing.T) {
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
	// The cached bearer now has 30 seconds left, and the grant is at quota.
	hash := sha256.Sum256([]byte(first))
	cached := a.tokens[hash]
	cached.Expires = now.Add(30 * time.Second)
	a.tokens[hash] = cached
	for i := 1; i < maxTokensPerGrant; i++ {
		a.tokens[sha256.Sum256([]byte(fmt.Sprint("filler", i)))] = accessToken{ClientID: grant.ClientID, SubjectID: subject.ID, PrimaryEmail: subject.Email, Expires: now.Add(time.Hour)}
	}
	if code, got := exchange(); code != http.StatusOK || got != first {
		t.Fatalf("replay at quota = %d %q, want the cached bearer", code, got)
	}
}
