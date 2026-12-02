// Package dwd implements opt-in Workspace domain-wide delegation for local tests.
package dwd

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/misfitdev/floci-gws/internal/callback"
)

const (
	grantType         = "urn:ietf:params:oauth:grant-type:jwt-bearer"
	grantPath         = "/_floci/dwd/grants/"
	tokenTTL          = time.Hour
	maxTokens         = 4096
	maxTokensPerGrant = 512
)

type Config struct {
	TokenURL   string
	AdminToken string
}

type Subject struct {
	ID    string
	Email string
	Admin bool
	// Epoch changes when the subject is deactivated or renamed, and Generation
	// when Workspace state is replaced. A token issued under different values
	// is never valid again.
	Epoch      uint64
	Generation uint64
}

type Store interface {
	DWDSubject(key string) (Subject, bool)
	LoadDWDGrants(ctx context.Context) ([]Grant, error)
	SaveDWDGrant(ctx context.Context, grant Grant) error
	DeleteDWDGrant(ctx context.Context, clientID string) error
}

type Authority struct {
	store    Store
	tokenURL string
	admin    [32]byte
	now      func() time.Time

	// The Workspace request lock serializes token issuance, authorization,
	// directory changes, and grant updates. No bearer is stored on disk.
	grants   map[string]registeredGrant
	accounts map[string]string
	tokens   map[[32]byte]accessToken
	// exchanged maps an assertion hash to the bearer it produced. Holding the
	// bearer here exposes nothing beyond the assertion that already yields it.
	exchanged map[[32]byte]exchangedAssertion
}

type exchangedAssertion struct {
	bearer    string
	tokenHash [32]byte
}

// current reports whether the token was issued under the subject's present
// identity: same primary email, credential epoch, and state generation.
func (t accessToken) current(subject Subject) bool {
	return subject.Email == t.PrimaryEmail && subject.Epoch == t.SubjectEpoch && subject.Generation == t.Generation
}

type accessToken struct {
	ClientID     string
	SubjectID    string
	PrimaryEmail string
	SubjectEpoch uint64
	Generation   uint64
	Scopes       []string
	Expires      time.Time
}

func New(ctx context.Context, store Store, config Config) (*Authority, error) {
	u, err := url.Parse(config.TokenURL)
	if err != nil || !callback.ValidAuthority(u) || u.User != nil || u.Path != "/token" || strings.ContainsAny(config.TokenURL, "?#") ||
		(u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("DWD token URL must be an HTTP(S) URL ending in /token without query or fragment")
	}
	if len(config.AdminToken) < 24 || len(strings.Fields(config.AdminToken)) != 1 || strings.TrimSpace(config.AdminToken) != config.AdminToken {
		return nil, errors.New("DWD admin token must contain at least 24 non-whitespace characters")
	}
	a := &Authority{
		store: store, tokenURL: config.TokenURL, admin: sha256.Sum256([]byte(config.AdminToken)), now: time.Now,
		grants: make(map[string]registeredGrant), accounts: make(map[string]string), tokens: make(map[[32]byte]accessToken), exchanged: make(map[[32]byte]exchangedAssertion),
	}
	grants, err := store.LoadDWDGrants(ctx)
	if err != nil {
		return nil, err
	}
	for _, grant := range grants {
		registered, err := validateGrant(grant)
		if err != nil {
			return nil, err
		}
		if a.accounts[registered.ServiceAccount] != "" {
			return nil, errors.New("duplicate service account in stored DWD grants")
		}
		a.setGrant(registered)
	}
	return a, nil
}

func (a *Authority) isAdmin(r *http.Request) bool {
	hash := sha256.Sum256([]byte(bearerToken(r)))
	return subtle.ConstantTimeCompare(hash[:], a.admin[:]) == 1
}

// Authorize runs under the same request lock as the Workspace operation.
func (a *Authority) Authorize(w http.ResponseWriter, r *http.Request) bool {
	path := r.URL.Path
	if fixturePath(path) {
		return a.requireAdmin(w, r)
	}
	if !workspacePath(path) {
		apiError(w, http.StatusNotFound, "NOT_FOUND", "notFound", "Workspace route not found")
		return false
	}
	hash := sha256.Sum256([]byte(bearerToken(r)))
	token, ok := a.tokens[hash]
	if !ok || !a.now().Before(token.Expires) {
		delete(a.tokens, hash)
		bearerError(w, http.StatusUnauthorized, "Invalid or missing delegated access token")
		return false
	}
	subject, active := a.store.DWDSubject(token.SubjectID)
	if !active || !token.current(subject) {
		delete(a.tokens, hash)
		bearerError(w, http.StatusUnauthorized, "Delegated subject is unavailable")
		return false
	}
	rule, ok := policyFor(r.Method, r.URL.EscapedPath())
	if !ok {
		apiError(w, http.StatusNotImplemented, "UNIMPLEMENTED", "notImplemented", "This Workspace method is not implemented")
		return false
	}
	if !rule.authorize(token.Scopes, subject) {
		if rule.admin && !subject.Admin {
			apiError(w, http.StatusForbidden, "PERMISSION_DENIED", "forbidden", "Delegated subject lacks Workspace administrator privileges")
		} else {
			w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope"`)
			apiError(w, http.StatusForbidden, "PERMISSION_DENIED", "insufficientPermissions", "Delegated token lacks an accepted scope")
		}
		return false
	}
	return true
}

func (a *Authority) requireAdmin(w http.ResponseWriter, r *http.Request) bool {
	if a.isAdmin(r) {
		return true
	}
	bearerError(w, http.StatusUnauthorized, "An emulator admin token is required")
	return false
}

func (a *Authority) issue(subject Subject, clientID string, scopes []string, now time.Time) (string, bool) {
	used := 0
	for _, token := range a.tokens {
		if token.ClientID == clientID {
			used++
		}
	}
	if len(a.tokens) >= maxTokens || used >= maxTokensPerGrant {
		used = 0
		for hash, token := range a.tokens {
			if !now.Before(token.Expires) {
				delete(a.tokens, hash)
				continue
			}
			current, active := a.store.DWDSubject(token.SubjectID)
			if !active || !token.current(current) {
				delete(a.tokens, hash)
				continue
			}
			if token.ClientID == clientID {
				used++
			}
		}
	}
	if len(a.tokens) >= maxTokens || used >= maxTokensPerGrant {
		return "", false
	}
	bearer := "fgws-dwd-" + rand.Text() + rand.Text()
	a.tokens[sha256.Sum256([]byte(bearer))] = accessToken{
		ClientID: clientID, SubjectID: subject.ID, PrimaryEmail: subject.Email, SubjectEpoch: subject.Epoch, Generation: subject.Generation, Scopes: scopes, Expires: now.Add(tokenTTL),
	}
	return bearer, true
}

func (a *Authority) revoke(clientID string) {
	maps.DeleteFunc(a.tokens, func(_ [32]byte, token accessToken) bool { return token.ClientID == clientID })
}

// Wrap adds the JWT grant and private grant control routes. Existing OIDC code
// exchange stays on the same token endpoint when sign-in is also configured.
func (a *Authority) Wrap(other http.Handler, serialize func(http.Handler) http.Handler, oidc bool) http.Handler {
	exchange := serialize(http.HandlerFunc(a.exchange))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == strings.TrimSuffix(grantPath, "/") || strings.HasPrefix(r.URL.Path, grantPath):
			a.manageGrant(w, r, serialize)
		case r.URL.Path == "/_floci/fixtures/oidc/clients" && oidc:
			if a.requireAdmin(w, r) {
				other.ServeHTTP(w, r)
			}
		case r.URL.Path == "/token" && r.Method == http.MethodPost:
			r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
			if err := r.ParseForm(); err != nil || len(r.PostForm["grant_type"]) != 1 || r.PostForm.Get("grant_type") == "" {
				oauthError(w, http.StatusBadRequest, "invalid_request")
				return
			}
			if r.PostForm.Get("grant_type") == "authorization_code" && oidc {
				other.ServeHTTP(w, r)
			} else {
				exchange.ServeHTTP(w, r)
			}
		default:
			other.ServeHTTP(w, r)
		}
	})
}

func writeJSON(w http.ResponseWriter, status int, response any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(response)
}

func oauthError(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Pragma", "no-cache")
	writeJSON(w, status, map[string]string{"error": code})
}

func bearerError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
	apiError(w, status, "UNAUTHENTICATED", "authError", message)
}

func apiError(w http.ResponseWriter, status int, code, reason, message string) {
	writeJSON(w, status, map[string]any{"error": map[string]any{
		"code": status, "message": message, "status": code,
		"errors": []map[string]string{{"domain": "global", "reason": reason, "message": message}},
	}})
}
