package dwd

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/mail"
	"slices"
	"strings"
)

type Grant struct {
	ClientID       string   `json:"client_id"`
	ServiceAccount string   `json:"service_account"`
	KeyID          string   `json:"key_id,omitempty"`
	PublicKey      string   `json:"public_key_pem"`
	Scopes         []string `json:"scopes"`
}

type registeredGrant struct {
	Grant
	key *rsa.PublicKey
}

func validateGrant(grant Grant) (registeredGrant, error) {
	if !validClientID(grant.ClientID) {
		return registeredGrant{}, errors.New("client_id must be a numeric OAuth client ID")
	}
	address, err := mail.ParseAddress(grant.ServiceAccount)
	if err != nil || address.Address != grant.ServiceAccount || !strings.HasSuffix(grant.ServiceAccount, ".iam.gserviceaccount.com") ||
		grant.ServiceAccount != strings.ToLower(grant.ServiceAccount) {
		return registeredGrant{}, errors.New("service_account must be a service-account email")
	}
	if len(grant.KeyID) > 256 {
		return registeredGrant{}, errors.New("key_id is too long")
	}
	block, rest := pem.Decode([]byte(grant.PublicKey))
	if block == nil || block.Type != "PUBLIC KEY" || len(strings.TrimSpace(string(rest))) != 0 {
		return registeredGrant{}, errors.New("public_key_pem must contain one PKIX public key")
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return registeredGrant{}, errors.New("invalid PKIX public key")
	}
	key, ok := parsed.(*rsa.PublicKey)
	if !ok || key.N.BitLen() < 2048 || key.N.BitLen() > 8192 {
		return registeredGrant{}, errors.New("expected an RSA public key from 2048 to 8192 bits")
	}
	if len(grant.Scopes) == 0 {
		return registeredGrant{}, errors.New("at least one supported Workspace scope is required")
	}
	scopes := slices.Clone(grant.Scopes)
	slices.Sort(scopes)
	scopes = slices.Compact(scopes)
	for _, scope := range scopes {
		if !acceptedScope(scope) {
			return registeredGrant{}, errors.New("unsupported Workspace scope in grant")
		}
	}
	grant.Scopes = scopes
	grant.PublicKey = string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: block.Bytes}))
	return registeredGrant{Grant: grant, key: key}, nil
}

func validClientID(id string) bool {
	return id != "" && len(id) <= 32 && strings.Trim(id, "0123456789") == ""
}

func (a *Authority) setGrant(grant registeredGrant) {
	if old, exists := a.grants[grant.ClientID]; exists {
		delete(a.accounts, old.ServiceAccount)
	}
	a.grants[grant.ClientID] = grant
	a.accounts[grant.ServiceAccount] = grant.ClientID
	a.revoke(grant.ClientID)
}

func (a *Authority) manageGrant(w http.ResponseWriter, r *http.Request) {
	if !a.requireAdmin(w, r) {
		return
	}
	id := strings.TrimPrefix(r.URL.Path, grantPath)
	if !validClientID(id) {
		apiError(w, http.StatusNotFound, "NOT_FOUND", "notFound", "Expected a numeric DWD client ID")
		return
	}
	old, exists := a.grants[id]
	switch r.Method {
	case http.MethodGet:
		if !exists {
			apiError(w, http.StatusNotFound, "NOT_FOUND", "notFound", "DWD grant not found")
			return
		}
		writeJSON(w, http.StatusOK, old.Grant)
	case http.MethodPut:
		a.putGrant(w, r, id, old, exists)
	case http.MethodDelete:
		if exists {
			if err := a.store.DeleteDWDGrant(r.Context(), id); err != nil {
				apiError(w, http.StatusInternalServerError, "INTERNAL", "internalError", "Could not remove grant")
				return
			}
			delete(a.accounts, old.ServiceAccount)
			delete(a.grants, id)
			a.revoke(id)
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		w.Header().Set("Allow", "GET, PUT, DELETE")
		apiError(w, http.StatusMethodNotAllowed, "INVALID_ARGUMENT", "invalid", "Unsupported grant operation")
	}
}

func (a *Authority) putGrant(w http.ResponseWriter, r *http.Request, id string, old registeredGrant, exists bool) {
	var request Grant
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil || decoder.Decode(new(any)) != io.EOF ||
		(request.ClientID != "" && request.ClientID != id) {
		apiError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "invalid", "Invalid DWD grant")
		return
	}
	request.ClientID = id
	registered, err := validateGrant(request)
	if err != nil {
		apiError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "invalid", err.Error())
		return
	}
	if prior := a.accounts[registered.ServiceAccount]; prior != "" && prior != id {
		apiError(w, http.StatusConflict, "ALREADY_EXISTS", "duplicate", "Service account already has another client ID")
		return
	}
	if exists && old.ServiceAccount == registered.ServiceAccount && old.KeyID == registered.KeyID &&
		old.PublicKey == registered.PublicKey && slices.Equal(old.Scopes, registered.Scopes) {
		writeJSON(w, http.StatusOK, old.Grant)
		return
	}
	if err := a.store.SaveDWDGrant(r.Context(), registered.Grant); err != nil {
		apiError(w, http.StatusInternalServerError, "INTERNAL", "internalError", "Could not save grant")
		return
	}
	a.setGrant(registered)
	writeJSON(w, http.StatusOK, registered.Grant)
}
