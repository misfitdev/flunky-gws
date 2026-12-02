package directory

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
)

// Resource JSON preserves the API's extensible profile fields. Identities,
// address uniqueness, ownership, memberships, and audit sequence are SQL keys
// and relationships, rather than one serialized organization snapshot.
func createRecordSchema(ctx context.Context, tx *sql.Tx) error {
	for _, statement := range []string{
		`CREATE TABLE organizations (singleton INTEGER PRIMARY KEY CHECK(singleton=1), organization TEXT NOT NULL UNIQUE, next_id INTEGER NOT NULL, primary_domain TEXT NOT NULL, audit_sequence INTEGER NOT NULL)`,
		`CREATE TABLE workspace_resources (organization TEXT NOT NULL REFERENCES organizations(organization), kind TEXT NOT NULL CHECK(kind IN ('user','group','external_member','orgunit','transfer','drive_file','calendar_event','spreadsheet','watch')), id TEXT NOT NULL, payload TEXT NOT NULL, PRIMARY KEY(organization,kind,id))`,
		`CREATE TABLE resource_relations (organization TEXT NOT NULL, owner_kind TEXT NOT NULL, owner_id TEXT NOT NULL, relation TEXT NOT NULL, target_kind TEXT NOT NULL, target_id TEXT NOT NULL, payload TEXT, PRIMARY KEY(organization,owner_kind,owner_id,relation,target_kind,target_id), FOREIGN KEY(organization,owner_kind,owner_id) REFERENCES workspace_resources(organization,kind,id) DEFERRABLE INITIALLY DEFERRED, FOREIGN KEY(organization,target_kind,target_id) REFERENCES workspace_resources(organization,kind,id) DEFERRABLE INITIALLY DEFERRED)`,
		`CREATE TABLE identity_addresses (organization TEXT NOT NULL, address TEXT NOT NULL, owner_kind TEXT NOT NULL CHECK(owner_kind IN ('user','group')), owner_id TEXT NOT NULL, PRIMARY KEY(organization,address), FOREIGN KEY(organization,owner_kind,owner_id) REFERENCES workspace_resources(organization,kind,id) DEFERRABLE INITIALLY DEFERRED)`,
		`CREATE TABLE audit_activities (organization TEXT NOT NULL REFERENCES organizations(organization), sequence INTEGER NOT NULL, payload TEXT NOT NULL, PRIMARY KEY(organization,sequence))`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

type resourceKey struct{ kind, id string }
type relationKey struct{ ownerKind, ownerID, relation, targetKind, targetID string }

type recordRows struct {
	resources  map[resourceKey]string
	relations  map[relationKey]string
	addresses  map[string]storedRef
	activities map[uint64]string
}

func persistRecords(ctx context.Context, tx *sql.Tx, s stateSnapshot, previous *recordRows, committed *recordRows) error {
	if err := validateSnapshot(s, s.Organization, false); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO organizations (singleton,organization,next_id,primary_domain,audit_sequence) VALUES (1,?,?,?,?) ON CONFLICT(singleton) DO UPDATE SET next_id=excluded.next_id,primary_domain=excluded.primary_domain,audit_sequence=excluded.audit_sequence WHERE next_id!=excluded.next_id OR primary_domain!=excluded.primary_domain OR audit_sequence!=excluded.audit_sequence`, s.Organization, s.Next, s.Primary, s.AuditSeq); err != nil {
		return err
	}
	if previous == nil {
		for _, table := range []string{"resource_relations", "identity_addresses", "audit_activities", "workspace_resources"} {
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE organization=?", s.Organization); err != nil {
				return err
			}
		}
		previous = &recordRows{}
	}
	next := recordRows{resources: make(map[resourceKey]string), relations: make(map[relationKey]string),
		addresses: s.Emails, activities: make(map[uint64]string)}
	insertResource := func(kind, id string, payload any) error {
		raw, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		key := resourceKey{kind, id}
		if _, duplicate := next.resources[key]; duplicate {
			return fmt.Errorf("duplicate %s identity %q", kind, id)
		}
		encoded := string(raw)
		next.resources[key] = encoded
		if previous.resources[key] == encoded {
			return nil
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO workspace_resources (organization,kind,id,payload) VALUES (?,?,?,?) ON CONFLICT(organization,kind,id) DO UPDATE SET payload=excluded.payload", s.Organization, kind, id, encoded)
		return err
	}
	insertRelation := func(ownerKind, ownerID, relation, targetKind, targetID string, payload any) error {
		var value any
		var encoded string
		if payload != nil {
			raw, err := json.Marshal(payload)
			if err != nil {
				return err
			}
			encoded = string(raw)
			value = encoded
		}
		key := relationKey{ownerKind, ownerID, relation, targetKind, targetID}
		if _, duplicate := next.relations[key]; duplicate {
			return fmt.Errorf("duplicate %s relationship on %s %q", relation, ownerKind, ownerID)
		}
		next.relations[key] = encoded
		if prior, exists := previous.relations[key]; exists && prior == encoded {
			return nil
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO resource_relations (organization,owner_kind,owner_id,relation,target_kind,target_id,payload) VALUES (?,?,?,?,?,?,?) ON CONFLICT(organization,owner_kind,owner_id,relation,target_kind,target_id) DO UPDATE SET payload=excluded.payload", s.Organization, ownerKind, ownerID, relation, targetKind, targetID, value)
		return err
	}
	for id, user := range s.Users {
		if err := insertResource("user", id, user); err != nil {
			return err
		}
	}
	externals := map[string]string{}
	for id, group := range s.Groups {
		base := *group
		base.Members = nil
		if err := insertResource("group", id, &base); err != nil {
			return err
		}
		for memberID, member := range group.Members {
			kind := "user"
			if str(member.Data, "type") == "GROUP" {
				kind = "group"
			} else if s.Users[memberID] == nil {
				kind = "external_member"
				address := str(member.Data, "email")
				if prior, exists := externals[memberID]; exists {
					if prior != address {
						return errors.New("external member identity has conflicting emails")
					}
				} else {
					externals[memberID] = address
					if err := insertResource(kind, memberID, object{"id": memberID, "email": address}); err != nil {
						return err
					}
				}
			}
			if err := insertRelation("group", id, "membership", kind, memberID, member); err != nil {
				return err
			}
		}
	}
	for _, units := range s.OrgUnits {
		for _, unit := range units {
			id := str(unit.Data, "orgUnitId")
			if err := insertResource("orgunit", id, unit); err != nil {
				return err
			}
			if parent := str(unit.Data, "parentOrgUnitId"); parent != "" {
				if err := insertRelation("orgunit", id, "parent", "orgunit", parent, nil); err != nil {
					return err
				}
			}
		}
	}
	for id, user := range s.Users {
		if user.Deleted {
			continue
		}
		if path := str(user.Data, "orgUnitPath"); path != "" && path != "/" {
			unit := s.OrgUnits[user.Customer][path]
			if unit == nil {
				return errors.New("user organizational unit is missing")
			}
			if err := insertRelation("user", id, "orgunit", "orgunit", str(unit.Data, "orgUnitId"), nil); err != nil {
				return err
			}
		}
	}
	for kind, items := range map[string]map[string]object{"transfer": s.Transfers, "drive_file": s.DriveFiles, "calendar_event": s.CalendarEvents} {
		for id, item := range items {
			if err := insertResource(kind, id, item); err != nil {
				return err
			}
			if kind == "transfer" {
				for relation, field := range map[string]string{"old_owner": "oldOwnerUserId", "new_owner": "newOwnerUserId"} {
					if err := insertRelation(kind, id, relation, "user", str(item, field), nil); err != nil {
						return err
					}
				}
			} else {
				if err := insertRelation(kind, id, "owner", "user", str(item, "ownerUserId"), nil); err != nil {
					return err
				}
			}
		}
	}
	for id, sheet := range s.Spreadsheets {
		if err := insertResource("spreadsheet", id, sheet); err != nil {
			return err
		}
	}
	for id, watch := range s.Watches {
		if err := insertResource("watch", id, watch); err != nil {
			return err
		}
	}
	for address, owner := range s.Emails {
		if previous.addresses[address] == owner {
			continue
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO identity_addresses (organization,address,owner_kind,owner_id) VALUES (?,?,?,?) ON CONFLICT(organization,address) DO UPDATE SET owner_kind=excluded.owner_kind,owner_id=excluded.owner_id", s.Organization, address, owner.Kind, owner.ID); err != nil {
			return err
		}
	}
	for _, activity := range s.Activities {
		identity, _ := activity.Data["id"].(map[string]any)
		sequence, err := strconv.ParseUint(str(identity, "uniqueQualifier"), 10, 64)
		if err != nil {
			return err
		}
		raw, err := json.Marshal(activity)
		if err != nil {
			return err
		}
		encoded := string(raw)
		next.activities[sequence] = encoded
		if previous.activities[sequence] == encoded {
			continue
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO audit_activities (organization,sequence,payload) VALUES (?,?,?) ON CONFLICT(organization,sequence) DO UPDATE SET payload=excluded.payload", s.Organization, sequence, encoded); err != nil {
			return err
		}
	}
	// Relationships have deferred foreign keys. Remove obsolete edges and
	// identities before their targets, all in the transaction with the outbox.
	for key := range previous.relations {
		if _, retained := next.relations[key]; !retained {
			if _, err := tx.ExecContext(ctx, "DELETE FROM resource_relations WHERE organization=? AND owner_kind=? AND owner_id=? AND relation=? AND target_kind=? AND target_id=?",
				s.Organization, key.ownerKind, key.ownerID, key.relation, key.targetKind, key.targetID); err != nil {
				return err
			}
		}
	}
	for address := range previous.addresses {
		if _, retained := next.addresses[address]; !retained {
			if _, err := tx.ExecContext(ctx, "DELETE FROM identity_addresses WHERE organization=? AND address=?", s.Organization, address); err != nil {
				return err
			}
		}
	}
	for key := range previous.resources {
		if _, retained := next.resources[key]; !retained {
			if _, err := tx.ExecContext(ctx, "DELETE FROM workspace_resources WHERE organization=? AND kind=? AND id=?", s.Organization, key.kind, key.id); err != nil {
				return err
			}
		}
	}
	for sequence := range previous.activities {
		if _, retained := next.activities[sequence]; !retained {
			if _, err := tx.ExecContext(ctx, "DELETE FROM audit_activities WHERE organization=? AND sequence=?", s.Organization, sequence); err != nil {
				return err
			}
		}
	}
	*committed = next
	return nil
}

func loadRecords(ctx context.Context, db *sql.DB) (stateSnapshot, error) {
	s := stateSnapshot{Version: 1, Groups: map[string]*storedRecord{}, Users: map[string]*storedRecord{}, Emails: map[string]storedRef{}, OrgUnits: map[string]map[string]*storedRecord{}, Transfers: map[string]object{}, DriveFiles: map[string]object{}, CalendarEvents: map[string]object{}, Spreadsheets: map[string]*spreadsheetRecord{}, Watches: map[string]storedWatch{}}
	if err := db.QueryRowContext(ctx, "SELECT organization,next_id,primary_domain,audit_sequence FROM organizations WHERE singleton=1").Scan(&s.Organization, &s.Next, &s.Primary, &s.AuditSeq); err != nil {
		return s, err
	}
	rows, err := db.QueryContext(ctx, "SELECT kind,id,payload FROM workspace_resources WHERE organization=?", s.Organization)
	if err != nil {
		return s, err
	}
	for rows.Next() {
		var kind, id, payload string
		if err := rows.Scan(&kind, &id, &payload); err != nil {
			rows.Close()
			return s, err
		}
		switch kind {
		case "user", "group", "orgunit":
			var record storedRecord
			if err := json.Unmarshal([]byte(payload), &record); err != nil {
				rows.Close()
				return s, err
			}
			switch kind {
			case "user":
				s.Users[id] = &record
			case "group":
				record.Members = map[string]*storedRecord{}
				s.Groups[id] = &record
			case "orgunit":
				if s.OrgUnits[record.Customer] == nil {
					s.OrgUnits[record.Customer] = map[string]*storedRecord{}
				}
				s.OrgUnits[record.Customer][str(record.Data, "orgUnitPath")] = &record
			}
		case "transfer", "drive_file", "calendar_event":
			var object object
			if err := json.Unmarshal([]byte(payload), &object); err != nil {
				rows.Close()
				return s, err
			}
			switch kind {
			case "transfer":
				s.Transfers[id] = object
			case "drive_file":
				s.DriveFiles[id] = object
			case "calendar_event":
				s.CalendarEvents[id] = object
			}
		case "spreadsheet":
			var sheet spreadsheetRecord
			if err := json.Unmarshal([]byte(payload), &sheet); err != nil {
				rows.Close()
				return s, err
			}
			s.Spreadsheets[id] = &sheet
		case "watch":
			var watch storedWatch
			if err := json.Unmarshal([]byte(payload), &watch); err != nil {
				rows.Close()
				return s, err
			}
			s.Watches[id] = watch
		case "external_member":
		default:
			rows.Close()
			return s, fmt.Errorf("unknown stored resource kind %q", kind)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return s, err
	}
	rows, err = db.QueryContext(ctx, "SELECT owner_id,target_id,payload FROM resource_relations WHERE organization=? AND relation='membership'", s.Organization)
	if err != nil {
		return s, err
	}
	for rows.Next() {
		var owner, id, payload string
		if err := rows.Scan(&owner, &id, &payload); err != nil {
			rows.Close()
			return s, err
		}
		var member storedRecord
		if err := json.Unmarshal([]byte(payload), &member); err != nil {
			rows.Close()
			return s, err
		}
		if s.Groups[owner] == nil {
			rows.Close()
			return s, errors.New("membership owner is missing")
		}
		s.Groups[owner].Members[id] = &member
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return s, err
	}
	rows, err = db.QueryContext(ctx, "SELECT address,owner_kind,owner_id FROM identity_addresses WHERE organization=?", s.Organization)
	if err != nil {
		return s, err
	}
	for rows.Next() {
		var address string
		var ref storedRef
		if err := rows.Scan(&address, &ref.Kind, &ref.ID); err != nil {
			rows.Close()
			return s, err
		}
		s.Emails[address] = ref
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return s, err
	}
	rows, err = db.QueryContext(ctx, "SELECT payload FROM audit_activities WHERE organization=? ORDER BY sequence", s.Organization)
	if err != nil {
		return s, err
	}
	for rows.Next() {
		var payload string
		if err := rows.Scan(&payload); err != nil {
			rows.Close()
			return s, err
		}
		var activity storedAudit
		if err := json.Unmarshal([]byte(payload), &activity); err != nil {
			rows.Close()
			return s, err
		}
		s.Activities = append(s.Activities, activity)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return s, err
	}
	if err := validateSnapshot(s, s.Organization, false); err != nil {
		return s, err
	}
	return s, nil
}
