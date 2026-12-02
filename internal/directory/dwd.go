package directory

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/misfitdev/floci-gws/internal/dwd"
)

// DWDSubject is read with the Workspace request lock held by the caller.
func (d *Directory) DWDSubject(key string) (dwd.Subject, bool) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	record := d.findWorkspaceUserLocked(key)
	if !d.activeWorkspaceUser(record) {
		return dwd.Subject{}, false
	}
	return dwd.Subject{
		ID: str(record.data, "id"), Email: str(record.data, "primaryEmail"),
		Admin:      record.data["isAdmin"] == true,
		Epoch:      record.credentialEpoch,
		Generation: d.importGeneration,
	}, true
}

func (d *Directory) LoadDWDGrants(ctx context.Context) ([]dwd.Grant, error) {
	if d.db == nil {
		return nil, nil
	}
	rows, err := d.db.QueryContext(ctx, "SELECT client_id, grant_json FROM dwd_grants")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var grants []dwd.Grant
	for rows.Next() {
		var id string
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		var grant dwd.Grant
		if err := json.Unmarshal(raw, &grant); err != nil {
			return nil, err
		}
		grant.ClientID = id
		grants = append(grants, grant)
	}
	return grants, rows.Err()
}

func (d *Directory) SaveDWDGrant(ctx context.Context, grant dwd.Grant) error {
	if d.db == nil {
		return nil
	}
	raw, err := json.Marshal(grant)
	if err != nil {
		return err
	}
	_, err = d.db.ExecContext(ctx, `INSERT INTO dwd_grants (client_id, grant_json) VALUES (?, ?)
		ON CONFLICT(client_id) DO UPDATE SET grant_json=excluded.grant_json`, grant.ClientID, raw)
	return err
}

func (d *Directory) DeleteDWDGrant(ctx context.Context, clientID string) error {
	if d.db == nil {
		return nil
	}
	_, err := d.db.ExecContext(ctx, "DELETE FROM dwd_grants WHERE client_id=?", clientID)
	return err
}

// ServeDWDAdminFixture seeds a Workspace administrator on the private emulator
// control surface. It is protected by the same admin credential as state import.
func (d *Directory) ServeDWDAdminFixture(w http.ResponseWriter, r *http.Request) {
	d.respondLocked(w, r, d.serveDWDAdminFixtureLocked)
}

func (d *Directory) serveDWDAdminFixtureLocked(w http.ResponseWriter, r *http.Request) {
	created, err := d.createUserLocked(r)
	if err != nil {
		writeError(w, err)
		return
	}
	user := d.users[str(created, "id")]
	d.setAdminStatusLocked(user, true)
	writeJSON(w, http.StatusCreated, user.data)
}
