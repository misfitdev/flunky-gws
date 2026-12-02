// Package oidc implements opt-in, test-only Google-shaped OpenID Connect.
package oidc

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/misfitdev/floci-gws/internal/callback"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

const (
	discoveryPath     = "/.well-known/openid-configuration"
	authorizePath     = "/o/oauth2/v2/auth"
	tokenPath         = "/token"
	jwksPath          = "/oauth2/v3/certs"
	userInfoPath      = "/v1/userinfo"
	clientPath        = "/_floci/fixtures/oidc/clients"
	codeTTL           = time.Minute
	tokenTTL          = time.Hour
	maxInFlight       = 4096
	maxCodesPerClient = 512
	maxAuthQuery      = 8 << 10
	maxTokenForm      = 16 << 10
)

type Server struct {
	issuer string
	store  Store
	signer jose.Signer
	jwks   jose.JSONWebKeySet

	registrationMu    sync.Mutex // serializes fixture client snapshot writes
	mu                sync.Mutex
	configuredClients map[string]client // immutable after startup
	fixtureClients    map[string]client
	codes             map[string]authorizationCode
	accessTokens      map[string]accessToken
	exchanging        int // reserved access-token slots, protected by mu
}

type authorizationCode struct {
	clientID    string
	redirectURI string
	user        User
	scopes      string
	nonce       string
	challenge   string
	method      string
	expires     time.Time
}

type accessToken struct {
	user    User
	scopes  string
	expires time.Time
}

func New(ctx context.Context, store Store, issuer string, clients []ClientRegistration) (*Server, error) {
	u, err := url.Parse(issuer)
	if err != nil || !callback.ValidAuthority(u) || u.User != nil || u.Path != "" || u.ForceQuery ||
		strings.ContainsAny(issuer, "?#") || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("OIDC issuer must be an HTTP(S) origin without a trailing slash")
	}
	s := &Server{
		issuer: issuer, store: store, configuredClients: make(map[string]client),
		fixtureClients: make(map[string]client), codes: make(map[string]authorizationCode),
		accessTokens: make(map[string]accessToken),
	}
	if err := s.loadClients(ctx, clients); err != nil {
		return nil, err
	}
	key, err := s.loadSigningKey(ctx)
	if err != nil {
		return nil, err
	}
	fingerprint := sha256.Sum256(x509.MarshalPKCS1PublicKey(&key.PublicKey))
	kid := base64.RawURLEncoding.EncodeToString(fingerprint[:])
	s.jwks.Keys = []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: kid, Algorithm: string(jose.RS256), Use: "sig"}}
	s.signer, err = jose.NewSigner(jose.SigningKey{
		Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: key, KeyID: kid},
	}, (&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Server) loadSigningKey(ctx context.Context) (*rsa.PrivateKey, error) {
	raw, err := s.store.LoadOIDCState(ctx, s.issuer, "signing-key")
	if err != nil {
		return nil, err
	}
	if raw != nil {
		key, err := x509.ParsePKCS1PrivateKey(raw)
		if err != nil || key.N.BitLen() < 2048 {
			return nil, errors.New("invalid persisted OIDC signing key")
		}
		return key, nil
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	if err := s.store.SaveOIDCState(ctx, s.issuer, "signing-key", x509.MarshalPKCS1PrivateKey(key)); err != nil {
		return nil, err
	}
	return key, nil
}

// Wrap serves OIDC routes independently of Workspace mutation transactions.
func (s *Server) Wrap(workspace http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+discoveryPath, s.discovery)
	mux.HandleFunc("GET "+jwksPath, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, s.jwks)
	})
	mux.HandleFunc("HEAD "+authorizePath, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Allow", "GET, POST")
		w.WriteHeader(http.StatusMethodNotAllowed)
	})
	mux.HandleFunc("GET "+authorizePath, s.authorize)
	mux.HandleFunc("POST "+authorizePath, s.authorize)
	mux.HandleFunc("POST "+tokenPath, s.exchange)
	mux.HandleFunc("GET "+userInfoPath, s.userInfo)
	mux.HandleFunc("POST "+userInfoPath, s.userInfo)
	mux.HandleFunc("POST "+clientPath, s.registerClient)
	// Keep method errors on OIDC paths within this mux.
	for path, allowed := range map[string]string{
		discoveryPath: "GET, HEAD", jwksPath: "GET, HEAD", authorizePath: "GET, POST",
		tokenPath: "POST", userInfoPath: "GET, HEAD, POST", clientPath: "POST",
	} {
		mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Allow", allowed)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		})
	}
	mux.Handle("/", workspace)
	return mux
}

func (s *Server) discovery(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                s.issuer,
		"authorization_endpoint":                s.issuer + authorizePath,
		"token_endpoint":                        s.issuer + tokenPath,
		"jwks_uri":                              s.issuer + jwksPath,
		"userinfo_endpoint":                     s.issuer + userInfoPath,
		"response_types_supported":              []string{"code"},
		"subject_types_supported":               []string{"public"},
		"grant_types_supported":                 []string{"authorization_code"},
		"id_token_signing_alg_values_supported": []string{"RS256"},
		"scopes_supported":                      []string{"openid", "email", "profile"},
		"claims_supported":                      []string{"iss", "sub", "aud", "iat", "exp", "email", "email_verified", "name", "given_name", "family_name", "hd", "nonce", "at_hash"},
		"code_challenge_methods_supported":      []string{"plain", "S256"},
		"token_endpoint_auth_methods_supported": []string{"client_secret_basic", "client_secret_post"},
	})
}

func (s *Server) identityClaims(user User, scopes string) map[string]any {
	claims := map[string]any{"sub": user.ID, "hd": s.store.OIDCDomain()}
	for _, scope := range strings.Fields(scopes) {
		switch scope {
		case "email":
			claims["email"], claims["email_verified"] = user.Email, true
		case "profile":
			claims["name"], claims["given_name"], claims["family_name"] = user.Name, user.GivenName, user.FamilyName
		}
	}
	return claims
}

func (s *Server) signIDToken(code authorizationCode, access string, now time.Time) (string, error) {
	claims := s.identityClaims(code.user, code.scopes)
	claims["iss"], claims["aud"] = s.issuer, code.clientID
	claims["iat"], claims["exp"] = now.Unix(), now.Add(tokenTTL).Unix()
	hash := sha256.Sum256([]byte(access))
	claims["at_hash"] = base64.RawURLEncoding.EncodeToString(hash[:len(hash)/2])
	if code.nonce != "" {
		claims["nonce"] = code.nonce
	}
	return jwt.Signed(s.signer).Claims(claims).Serialize()
}

func writeJSON(w http.ResponseWriter, status int, document any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(document)
}

func noStore(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
}

func oauthError(w http.ResponseWriter, status int, code string) {
	noStore(w)
	writeJSON(w, status, map[string]string{"error": code})
}
