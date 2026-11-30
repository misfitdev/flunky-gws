package oidc

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/misfitdev/floci-gws/internal/callback"
)

type User struct {
	ID         string
	Email      string
	Name       string
	GivenName  string
	FamilyName string
}

type Store interface {
	OIDCDomain() string
	OIDCUser(key string) (User, bool)
	OIDCUsers() []User
	LoadOIDCState(ctx context.Context, issuer, name string) ([]byte, error)
	SaveOIDCState(ctx context.Context, issuer, name string, payload []byte) error
}

// ClientRegistration is configuration for one confidential test client.
type ClientRegistration struct {
	ID           string   `json:"client_id"`
	Secret       string   `json:"client_secret"`
	RedirectURIs []string `json:"redirect_uris"`
}

type client struct {
	SecretHash   [32]byte `json:"secret_hash"`
	RedirectURIs []string `json:"redirect_uris"`
}

func (s *Server) loadClients(ctx context.Context, configured []ClientRegistration) error {
	stored, err := s.store.LoadOIDCState(ctx, s.issuer, "clients")
	if err != nil {
		return err
	}
	if stored != nil {
		if err := json.Unmarshal(stored, &s.fixtureClients); err != nil || s.fixtureClients == nil {
			return errors.New("invalid persisted OIDC client registrations")
		}
	}
	for _, registration := range configured {
		if _, exists := s.configuredClients[registration.ID]; exists {
			return errDuplicateClient
		}
		registered, err := validateClient(registration)
		if err != nil {
			return err
		}
		s.configuredClients[registration.ID] = registered
	}
	return nil
}

func validateClient(registration ClientRegistration) (client, error) {
	if registration.ID == "" || registration.Secret == "" || len(registration.RedirectURIs) == 0 {
		return client{}, errors.New("OIDC client requires client_id, client_secret and redirect_uris")
	}
	for _, address := range registration.RedirectURIs {
		u, err := url.Parse(address)
		if err != nil || !callback.Allowed(u) || strings.Contains(address, "#") {
			return client{}, errors.New("invalid OIDC client redirect URI")
		}
		query, err := url.ParseQuery(u.RawQuery)
		if err != nil || query.Has("code") || query.Has("state") || query.Has("error") {
			return client{}, errors.New("invalid OIDC client redirect URI query")
		}
	}
	return client{
		SecretHash: sha256.Sum256([]byte(registration.Secret)), RedirectURIs: slices.Clone(registration.RedirectURIs),
	}, nil
}

var errDuplicateClient = errors.New("duplicate OIDC client ID")

func (s *Server) client(id string) (client, bool) {
	if registered, ok := s.configuredClients[id]; ok {
		return registered, true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	registered, ok := s.fixtureClients[id]
	return registered, ok
}

func (s *Server) registerClient(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	var registration ClientRegistration
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&registration); err != nil || decoder.Decode(new(any)) != io.EOF {
		oauthError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	registered, err := validateClient(registration)
	if err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, configured := s.configuredClients[registration.ID]
	_, exists := s.fixtureClients[registration.ID]
	if configured || exists {
		oauthError(w, http.StatusConflict, "invalid_client")
		return
	}
	if len(s.fixtureClients) >= 256 {
		oauthError(w, http.StatusServiceUnavailable, "temporarily_unavailable")
		return
	}
	s.fixtureClients[registration.ID] = registered
	raw, err := json.Marshal(s.fixtureClients)
	if err == nil {
		err = s.store.SaveOIDCState(r.Context(), s.issuer, "clients", raw)
	}
	if err != nil {
		delete(s.fixtureClients, registration.ID)
		oauthError(w, http.StatusInternalServerError, "server_error")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"client_id": registration.ID})
}
