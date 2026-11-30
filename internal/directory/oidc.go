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
	user := d.users[key]
	if user == nil {
		address := strings.ToLower(key)
		user = d.users[d.emails[address].id]
		if user != nil && str(user.data, "primaryEmail") != address {
			return oidc.User{}, false
		}
	}
	return d.activeOIDCUser(user)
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
		if user, active := d.activeOIDCUser(record); active {
			users = append(users, user)
		}
	}
	slices.SortFunc(users, func(a, b oidc.User) int { return strings.Compare(a.Email, b.Email) })
	return users
}

func (d *Directory) activeOIDCUser(user *record) (oidc.User, bool) {
	if user == nil || user.deleted || user.domain != d.configured || user.data["archived"] == true || user.data["suspended"] == true || user.data["isGuestUser"] == true {
		return oidc.User{}, false
	}
	name, _ := user.data["name"].(map[string]any)
	return oidc.User{
		ID: str(user.data, "id"), Email: str(user.data, "primaryEmail"),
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
