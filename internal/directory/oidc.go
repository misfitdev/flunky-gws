package directory

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"

	"github.com/misfitdev/floci-gws/internal/oidc"
)

func (d *Directory) OIDCDomain() string {
	return d.configured
}

func (d *Directory) OIDCUser(key string) (oidc.User, bool) {
	d.requestMu.Lock()
	defer d.requestMu.Unlock()
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.storageErr != nil {
		return oidc.User{}, false
	}
	return d.oidcUser(d.findWorkspaceUserLocked(key))
}

// findWorkspaceUserLocked accepts an opaque ID or canonical primary email.
func (d *Directory) findWorkspaceUserLocked(key string) *record {
	if user := d.users[key]; user != nil {
		return user
	}
	address := strings.ToLower(key)
	ref := d.emails[address]
	if ref.kind != "user" {
		return nil
	}
	user := d.users[ref.id]
	if user == nil || str(user.data, "primaryEmail") != address {
		return nil
	}
	return user
}

func (d *Directory) OIDCUsers() []oidc.User {
	d.requestMu.Lock()
	defer d.requestMu.Unlock()
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.storageErr != nil {
		return nil
	}
	users := make([]oidc.User, 0, len(d.users))
	for _, record := range d.users {
		if user, active := d.oidcUser(record); active {
			users = append(users, user)
		}
	}
	slices.SortFunc(users, func(a, b oidc.User) int { return strings.Compare(a.Email, b.Email) })
	return users
}

func (d *Directory) activeWorkspaceUser(user *record) bool {
	return user != nil && !user.deleted && user.domain == d.configured &&
		user.data["archived"] != true && user.data["suspended"] != true && user.data["isGuestUser"] != true
}

func (d *Directory) oidcUser(user *record) (oidc.User, bool) {
	if !d.activeWorkspaceUser(user) {
		return oidc.User{}, false
	}
	name, _ := user.data["name"].(map[string]any)
	return oidc.User{
		ID: str(user.data, "id"), Email: str(user.data, "primaryEmail"),
		Epoch: user.credentialEpoch, Generation: d.importGeneration,
		Name: str(name, "fullName"), GivenName: str(name, "givenName"), FamilyName: str(name, "familyName"),
	}, true
}

// OIDC persistence is separate from Directory snapshots and HTTP fixture exports.
func (d *Directory) LoadOIDCState(ctx context.Context, issuer, name string) ([]byte, error) {
	if d.db == nil {
		return nil, nil
	}
	var payload []byte
	err := d.db.QueryRowContext(ctx, "SELECT payload FROM oidc_state WHERE issuer=? AND name=?", issuer, name).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return payload, err
}

func (d *Directory) SaveOIDCState(ctx context.Context, issuer, name string, payload []byte) error {
	if d.db == nil {
		return nil
	}
	_, err := d.db.ExecContext(ctx, `INSERT INTO oidc_state (issuer, name, payload) VALUES (?, ?, ?)
		ON CONFLICT(issuer, name) DO UPDATE SET payload=excluded.payload`, issuer, name, payload)
	return err
}
