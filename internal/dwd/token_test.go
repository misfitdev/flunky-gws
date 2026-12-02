package dwd

import (
	"context"
	"crypto/sha256"
	"testing"
	"time"
)

type subjectStore struct{ subject Subject }

func (s subjectStore) DWDSubject(string) (Subject, bool)            { return s.subject, true }
func (subjectStore) LoadDWDGrants(context.Context) ([]Grant, error) { return nil, nil }
func (subjectStore) SaveDWDGrant(context.Context, Grant) error      { return nil }
func (subjectStore) DeleteDWDGrant(context.Context, string) error   { return nil }

func TestReissueSkipsBearerNearExpiry(t *testing.T) {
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
	if got, _, ok := a.reissue(key, now); ok {
		t.Fatalf("reissued a bearer with 30s left: %q", got)
	}
	// The near-expiry bearer stays valid for callers that already hold it.
	if _, live := a.tokens[sha256.Sum256([]byte(bearer))]; !live {
		t.Fatal("renewal revoked a still-valid bearer")
	}
	fresh, _ := a.issue(subject, "client", []string{"scope"}, now)
	a.exchanged[key] = exchangedAssertion{bearer: fresh, tokenHash: sha256.Sum256([]byte(fresh))}
	if got, expires, ok := a.reissue(key, now); !ok || got != fresh || expires.Sub(now) < minReissueLifetime {
		t.Fatalf("reissue of a fresh bearer = %q %v %v", got, expires, ok)
	}
}
