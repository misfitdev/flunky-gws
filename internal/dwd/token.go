package dwd

import (
	"crypto/sha256"
	"net/http"
	"slices"
	"strings"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

type assertion struct {
	jwt.Claims
	Scope string `json:"scope"`
}

func (a *Authority) exchange(w http.ResponseWriter, r *http.Request) {
	if r.PostForm.Get("grant_type") != grantType {
		oauthError(w, http.StatusBadRequest, "unsupported_grant_type")
		return
	}
	if len(r.PostForm["assertion"]) != 1 || r.PostForm.Get("assertion") == "" {
		oauthError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	raw := r.PostForm.Get("assertion")
	if strings.Count(raw, ".") != 2 {
		oauthError(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	signed, err := jwt.ParseSigned(raw, []jose.SignatureAlgorithm{jose.RS256})
	if err != nil || len(signed.Headers) != 1 {
		oauthError(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	var unverified jwt.Claims
	// The unverified issuer only selects a configured verification key.
	if err := signed.UnsafeClaimsWithoutVerification(&unverified); err != nil || unverified.Issuer == "" {
		oauthError(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	grant, exists := a.grants[a.accounts[unverified.Issuer]]
	if !exists {
		oauthError(w, http.StatusUnauthorized, "unauthorized_client")
		return
	}
	var claims assertion
	now := a.now()
	kid := signed.Headers[0].KeyID
	if (kid != "" && kid != grant.KeyID) || signed.Claims(grant.key, &claims) != nil ||
		claims.Issuer != grant.ServiceAccount || !assertionValid(claims, now, a.tokenURL) {
		oauthError(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	scopes := strings.Fields(claims.Scope)
	if len(scopes) == 0 {
		oauthError(w, http.StatusBadRequest, "invalid_scope")
		return
	}
	for _, scope := range scopes {
		if !acceptedScope(scope) {
			oauthError(w, http.StatusBadRequest, "invalid_scope")
			return
		}
		if !slices.Contains(grant.Scopes, scope) {
			oauthError(w, http.StatusUnauthorized, "unauthorized_client")
			return
		}
	}
	subject, active := a.store.DWDSubject(claims.Subject)
	if !active || !strings.EqualFold(claims.Subject, subject.Email) {
		oauthError(w, http.StatusBadRequest, "invalid_grant")
		return
	}
	key := sha256.Sum256([]byte(raw))
	token, expires, renew := a.reissue(key, now)
	if renew {
		fresh, ok := a.issue(subject, grant.ClientID, scopes, now)
		switch {
		case ok:
			a.exchanged[key] = exchangedAssertion{bearer: fresh, tokenHash: sha256.Sum256([]byte(fresh))}
			token, expires = fresh, now.Add(tokenTTL)
		case token != "" && expires.Sub(now) >= time.Second:
			// At quota, a near-expiry bearer is better than a 503.
		default:
			oauthError(w, http.StatusServiceUnavailable, "temporarily_unavailable")
			return
		}
	}
	w.Header().Set("Pragma", "no-cache")
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token": token, "token_type": "Bearer", "expires_in": int(expires.Sub(now).Seconds()),
	})
}

func assertionValid(claims assertion, now time.Time, audience string) bool {
	if claims.Subject == "" || len(claims.Audience) != 1 || claims.Audience[0] != audience ||
		claims.IssuedAt == nil || claims.Expiry == nil {
		return false
	}
	issued, expires := claims.IssuedAt.Time(), claims.Expiry.Time()
	return !issued.After(now.Add(30*time.Second)) && now.Before(expires) &&
		expires.After(issued) && expires.Sub(issued) <= time.Hour &&
		(claims.NotBefore == nil || !claims.NotBefore.Time().After(now))
}

const minReissueLifetime = time.Minute

// reissue returns the bearer an identical assertion already produced while
// that bearer is still live, and whether a new bearer should be issued.
// Revocation, grant or subject changes, and expiry remove the bearer, so a
// replay after any of them issues a new one. A bearer near expiry is returned
// for fallback with renew set, because OAuth clients ignore expires_in <= 0.
func (a *Authority) reissue(key [32]byte, now time.Time) (string, time.Time, bool) {
	prior, ok := a.exchanged[key]
	if !ok {
		// Prune only on a miss so cache hits stay O(1) under the request lock.
		for hash, entry := range a.exchanged {
			if token, live := a.tokens[entry.tokenHash]; !live || !now.Before(token.Expires) {
				delete(a.exchanged, hash)
			}
		}
		return "", time.Time{}, true
	}
	token, live := a.tokens[prior.tokenHash]
	if !live || !now.Before(token.Expires) {
		delete(a.exchanged, key)
		return "", time.Time{}, true
	}
	subject, active := a.store.DWDSubject(token.SubjectID)
	if !active || !token.current(subject) {
		delete(a.tokens, prior.tokenHash)
		delete(a.exchanged, key)
		return "", time.Time{}, true
	}
	// The old bearer stays valid for callers that already hold it.
	return prior.bearer, token.Expires, token.Expires.Sub(now) < minReissueLifetime
}
