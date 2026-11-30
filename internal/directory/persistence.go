package directory

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gofrs/flock"

	_ "modernc.org/sqlite"

	"github.com/misfitdev/floci-gws/internal/callback"
)

type pendingNotice struct {
	ChannelID  string `json:"channelId"`
	State      string `json:"state"`
	Number     uint64 `json:"number"`
	Generation string `json:"generation"`
	Body       object `json:"body,omitempty"`
}

type storedRecord struct {
	Data      object                   `json:"data"`
	Domain    string                   `json:"domain"`
	Customer  string                   `json:"customer"`
	Aliases   []string                 `json:"aliases"`
	Deleted   bool                     `json:"deleted"`
	Members   map[string]*storedRecord `json:"members"`
	Photo     object                   `json:"photo"`
	Settings  object                   `json:"settings"`
	Labels    map[string]string        `json:"labels"`
	CreatedAt string                   `json:"createdAt,omitempty"`
	UpdatedAt string                   `json:"updatedAt,omitempty"`
}

type storedRef struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type storedAudit struct {
	Data       object    `json:"data"`
	Name       string    `json:"name"`
	Domain     string    `json:"domain"`
	ResourceID string    `json:"resourceId"`
	UserID     string    `json:"userId"`
	At         time.Time `json:"at"`
}

type storedWatch struct {
	Channel          object    `json:"channel"`
	Kind             string    `json:"kind"`
	Application      string    `json:"application"`
	UserKey          string    `json:"userKey"`
	EventName        string    `json:"eventName"`
	Event            string    `json:"event"`
	Domain           string    `json:"domain"`
	CustomerID       string    `json:"customerId"`
	ResourceID       string    `json:"resourceId"`
	UserID           string    `json:"userId"`
	GroupIDFilter    string    `json:"groupIdFilter"`
	FilterResourceID string    `json:"filterResourceId"`
	FilterParameter  string    `json:"filterParameter,omitempty"`
	Sequence         uint64    `json:"sequence"`
	Expires          time.Time `json:"expires"`
	Generation       string    `json:"generation,omitempty"`
}

type stateSnapshot struct {
	Version        int                                 `json:"version"`
	Organization   string                              `json:"organization"`
	Next           uint64                              `json:"next"`
	Primary        string                              `json:"primary"`
	Groups         map[string]*storedRecord            `json:"groups"`
	Users          map[string]*storedRecord            `json:"users"`
	Emails         map[string]storedRef                `json:"emails"`
	OrgUnits       map[string]map[string]*storedRecord `json:"orgUnits"`
	Activities     []storedAudit                       `json:"activities"`
	AuditSeq       uint64                              `json:"auditSeq"`
	Transfers      map[string]object                   `json:"transfers"`
	DriveFiles     map[string]object                   `json:"driveFiles"`
	CalendarEvents map[string]object                   `json:"calendarEvents"`
	Spreadsheets   map[string]*spreadsheetRecord       `json:"spreadsheets"`
	Watches        map[string]storedWatch              `json:"watches"`
}

func storeRecord(r *record) *storedRecord {
	if r == nil {
		return nil
	}
	m := make(map[string]*storedRecord, len(r.members))
	for id, member := range r.members {
		m[id] = storeRecord(member)
	}
	return &storedRecord{Data: r.data, Domain: r.domain, Customer: r.customer, Aliases: r.aliases, Deleted: r.deleted, Members: m, Photo: r.photo, Settings: r.settings, Labels: r.labels, CreatedAt: r.createdAt, UpdatedAt: r.updatedAt}
}

func restoreRecord(s *storedRecord) *record {
	if s == nil {
		return nil
	}
	m := make(map[string]*record, len(s.Members))
	for id, member := range s.Members {
		m[id] = restoreRecord(member)
	}
	return &record{data: s.Data, domain: s.Domain, customer: s.Customer, aliases: s.Aliases, deleted: s.Deleted, members: m, photo: s.Photo, settings: s.Settings, labels: s.Labels, createdAt: s.CreatedAt, updatedAt: s.UpdatedAt}
}

func (d *Directory) snapshotLocked() stateSnapshot {
	s := stateSnapshot{Version: 1, Organization: d.configured, Next: d.next, Primary: d.primary, Groups: make(map[string]*storedRecord), Users: make(map[string]*storedRecord), Emails: make(map[string]storedRef), OrgUnits: make(map[string]map[string]*storedRecord), AuditSeq: d.auditSeq, Transfers: d.transfers, DriveFiles: d.driveFiles, CalendarEvents: d.calendarEvents, Spreadsheets: d.spreadsheets, Watches: make(map[string]storedWatch)}
	for id, r := range d.groups {
		s.Groups[id] = storeRecord(r)
	}
	for id, r := range d.users {
		s.Users[id] = storeRecord(r)
	}
	for key, ref := range d.emails {
		s.Emails[key] = storedRef{ref.kind, ref.id}
	}
	for customer, units := range d.orgUnits {
		s.OrgUnits[customer] = make(map[string]*storedRecord, len(units))
		for path, r := range units {
			s.OrgUnits[customer][path] = storeRecord(r)
		}
	}
	for _, a := range d.activities {
		s.Activities = append(s.Activities, storedAudit{a.data, a.name, a.domain, a.resourceID, a.userID, a.at})
	}
	for id, w := range d.watches {
		s.Watches[id] = storedWatch{Channel: w.channel, Kind: w.kind, Application: w.application, UserKey: w.userKey, EventName: w.eventName, Event: w.event, Domain: w.domain, CustomerID: w.customerID, ResourceID: w.resourceID, UserID: w.userID, GroupIDFilter: w.groupIDFilter, FilterResourceID: w.filterResourceID, FilterParameter: w.filterParameter, Sequence: w.sequence, Expires: w.expires, Generation: w.generation}
	}
	return s
}

func (d *Directory) restoreLocked(s stateSnapshot) error {
	if err := validateSnapshot(s, d.configured); err != nil {
		return err
	}
	d.next, d.primary, d.auditSeq = s.Next, s.Primary, s.AuditSeq
	d.groups = make(map[string]*record, len(s.Groups))
	d.users = make(map[string]*record, len(s.Users))
	d.emails = make(map[string]ref, len(s.Emails))
	d.orgUnits = make(map[string]map[string]*record, len(s.OrgUnits))
	for id, r := range s.Groups {
		d.groups[id] = restoreRecord(r)
		if len(d.groups[id].labels) == 0 {
			d.groups[id].labels = map[string]string{discussionLabel: ""}
		}
	}
	for id, r := range s.Users {
		d.users[id] = restoreRecord(r)
	}
	for key, r := range s.Emails {
		d.emails[key] = ref{r.Kind, r.ID}
	}
	for customer, units := range s.OrgUnits {
		d.orgUnits[customer] = make(map[string]*record, len(units))
		for path, r := range units {
			d.orgUnits[customer][path] = restoreRecord(r)
		}
	}
	d.activities = nil
	for _, a := range s.Activities {
		d.activities = append(d.activities, auditRecord{a.Data, a.Name, a.Domain, a.ResourceID, a.UserID, a.At})
	}
	d.transfers, d.driveFiles, d.calendarEvents, d.spreadsheets = s.Transfers, s.DriveFiles, s.CalendarEvents, s.Spreadsheets
	if d.transfers == nil {
		d.transfers = make(map[string]object)
	}
	if d.driveFiles == nil {
		d.driveFiles = make(map[string]object)
	}
	if d.calendarEvents == nil {
		d.calendarEvents = make(map[string]object)
	}
	if d.spreadsheets == nil {
		d.spreadsheets = make(map[string]*spreadsheetRecord)
	}
	for _, watch := range d.watches {
		d.stopWatchLocked(watch)
	}
	d.watches = make(map[string]*watchRegistration, len(s.Watches))
	for id, w := range s.Watches {
		watch := &watchRegistration{channel: w.Channel, kind: w.Kind, application: w.Application, userKey: w.UserKey, eventName: w.EventName, event: w.Event, domain: w.Domain, customerID: w.CustomerID, resourceID: w.ResourceID, userID: w.UserID, groupIDFilter: w.GroupIDFilter, filterResourceID: w.FilterResourceID, filterParameter: w.FilterParameter, sequence: w.Sequence, expires: w.Expires, generation: w.Generation}
		if watch.generation == "" {
			watch.generation = "legacy:" + id
		}
		watch.active.Store(true)
		d.watches[id] = watch
	}
	d.pending = nil
	d.resetOutbox = false
	return nil
}

func validateSnapshot(s stateSnapshot, organization string) error {
	if s.Next > math.MaxInt64 || s.AuditSeq > math.MaxInt64 {
		return errors.New("state counter exceeds storage range")
	}
	if s.Version != 1 || s.Organization != organization || s.Primary != organization {
		return errors.New("incompatible state organization or version")
	}
	customerID := customer(organization)
	expectedEmails := map[string]storedRef{}
	var largestID uint64
	markID := func(id string) {
		if value, err := strconv.ParseUint(id, 10, 64); err == nil {
			largestID = max(largestID, value)
		}
	}
	addAddress := func(address string, owner storedRef) error {
		canonical, _, err := email(address)
		if err != nil || canonical != address {
			return errors.New("invalid fixture email")
		}
		if _, duplicate := expectedEmails[address]; duplicate {
			return errors.New("duplicate fixture email")
		}
		expectedEmails[address] = owner
		return nil
	}
	for id, group := range s.Groups {
		if group == nil || str(group.Data, "id") != id || group.Customer != customerID {
			return fmt.Errorf("invalid group relationship %q", id)
		}
		markID(id)
		if group.Domain != organization {
			return errors.New("foreign group domain")
		}
		if err := addAddress(str(group.Data, "email"), storedRef{"group", id}); err != nil {
			return err
		}
		for _, alias := range group.Aliases {
			if err := addAddress(alias, storedRef{"group", id}); err != nil {
				return err
			}
		}
		for memberID, member := range group.Members {
			if member == nil || str(member.Data, "id") != memberID {
				return fmt.Errorf("invalid member relationship %q", memberID)
			}
			markID(memberID)
			if str(member.Data, "type") == "GROUP" && s.Groups[memberID] == nil {
				return errors.New("missing member group")
			}
		}
	}
	visiting, visited := map[string]bool{}, map[string]bool{}
	var visitGroup func(string) error
	visitGroup = func(id string) error {
		if visiting[id] {
			return errors.New("cyclic group membership in state fixture")
		}
		if visited[id] {
			return nil
		}
		visiting[id] = true
		for child, member := range s.Groups[id].Members {
			if str(member.Data, "type") == "GROUP" {
				if err := visitGroup(child); err != nil {
					return err
				}
			}
		}
		delete(visiting, id)
		visited[id] = true
		return nil
	}
	for id := range s.Groups {
		if err := visitGroup(id); err != nil {
			return err
		}
	}
	for id, user := range s.Users {
		if user == nil || str(user.Data, "id") != id || user.Customer != customerID {
			return fmt.Errorf("invalid user relationship %q", id)
		}
		markID(id)
		if user.Domain != organization {
			return errors.New("foreign user domain")
		}
		if err := addAddress(str(user.Data, "primaryEmail"), storedRef{"user", id}); err != nil {
			return err
		}
		for _, alias := range user.Aliases {
			if err := addAddress(alias, storedRef{"user", id}); err != nil {
				return err
			}
		}
	}
	if len(s.Emails) != len(expectedEmails) {
		return errors.New("fixture email index is incomplete")
	}
	for address, owner := range s.Emails {
		if expected, ok := expectedEmails[address]; ok && expected == owner {
			continue
		}
		return fmt.Errorf("invalid email relationship %q", address)
	}
	for owner, units := range s.OrgUnits {
		if owner != customerID {
			return errors.New("foreign organization unit")
		}
		for _, unit := range units {
			if unit == nil || unit.Customer != customerID {
				return errors.New("invalid organization unit")
			}
			markID(str(unit.Data, "orgUnitId"))
		}
	}
	for id, watch := range s.Watches {
		if watch.GroupIDFilter != "" || watch.FilterResourceID != "" && watch.FilterParameter == "" {
			return errors.New("legacy watch uses unimplemented target-resource filtering; stop and recreate that channel before upgrading")
		}
		target, err := url.Parse(str(watch.Channel, "address"))
		if str(watch.Channel, "id") != id || id == "" || len(id) > 64 || err != nil || !callback.Allowed(target) {
			return fmt.Errorf("invalid channel relationship %q", id)
		}
		if watch.Kind != "reports" && watch.Kind != "users" && watch.Kind != "aliases" {
			return errors.New("invalid watch kind")
		}
		markID(watch.Generation)
	}
	auditIdentities := map[uint64]bool{}
	for _, activity := range s.Activities {
		if activity.Domain != organization || activity.Data == nil || activity.At.IsZero() {
			return errors.New("invalid activity record")
		}
		identity, ok := activity.Data["id"].(map[string]any)
		if !ok {
			return errors.New("invalid activity identity")
		}
		qualifier, err := strconv.ParseUint(str(identity, "uniqueQualifier"), 10, 64)
		if err != nil || qualifier == 0 || qualifier > s.AuditSeq || auditIdentities[qualifier] {
			return errors.New("activity sequence counter would reuse an identity")
		}
		auditIdentities[qualifier] = true
	}
	for _, items := range []map[string]object{s.DriveFiles, s.CalendarEvents} {
		for id, item := range items {
			markID(id)
			if s.Users[str(item, "ownerUserId")] == nil {
				return errors.New("missing fixture owner")
			}
		}
	}
	for id, transfer := range s.Transfers {
		markID(id)
		if s.Users[str(transfer, "oldOwnerUserId")] == nil || s.Users[str(transfer, "newOwnerUserId")] == nil {
			return errors.New("missing transfer owner")
		}
	}
	for id, sheet := range s.Spreadsheets {
		if sheet == nil || sheet.id != id || len(sheet.tabs) == 0 {
			return errors.New("invalid spreadsheet identity")
		}
		markID(id)
		tabIDs := map[int64]bool{}
		titles := map[string]bool{}
		chartIDs := map[int64]bool{}
		var largestTab, largestChart int64 = -1, -1
		for _, tab := range sheet.tabs {
			if tab == nil || tab.id < 0 || tabIDs[tab.id] || tab.title == "" || titles[strings.ToLower(tab.title)] {
				return errors.New("invalid spreadsheet tab")
			}
			tabIDs[tab.id] = true
			titles[strings.ToLower(tab.title)] = true
			largestTab = max(largestTab, tab.id)
			if !tab.objectSheet && (tab.rows < 1 || tab.cols < 1 || tab.cols > 18278 || tab.rows > 10000000/tab.cols || len(tab.grid) > tab.rows) {
				return errors.New("invalid spreadsheet grid")
			}
			for _, row := range tab.grid {
				if len(row) > tab.cols {
					return errors.New("grid row exceeds columns")
				}
				for _, cell := range row {
					switch cell.(type) {
					case nil, string, bool, float64:
					default:
						return errors.New("invalid spreadsheet cell")
					}
				}
			}
			for _, chart := range tab.charts {
				chartID, ok := integer(chart["chartId"])
				if !ok || chartID < 0 || chartIDs[chartID] {
					return errors.New("invalid chart identity")
				}
				chartIDs[chartID] = true
				largestChart = max(largestChart, chartID)
			}
		}
		if sheet.nextTabID <= largestTab || sheet.nextChartID <= largestChart {
			return errors.New("spreadsheet ID counter would reuse an existing identity")
		}
	}
	if s.Next < largestID {
		return errors.New("state ID counter would reuse an existing identity")
	}
	return nil
}

func (d *Directory) encodeState() ([]byte, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return json.Marshal(d.snapshotLocked())
}

func (d *Directory) loadState(raw []byte) error {
	var s stateSnapshot
	if err := json.Unmarshal(raw, &s); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.restoreLocked(s)
}

// OpenForDomain opens one organization's durable state. The database directory
// must be writable by the server UID, including SQLite journal files.
func OpenForDomain(domain, path string) (*Directory, error) {
	if path == "" || path == ":memory:" || strings.HasPrefix(path, "file:") {
		return nil, errors.New("database path is required")
	}
	d, err := NewForDomain(domain)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if resolved, resolveErr := filepath.EvalSymlinks(path); resolveErr == nil {
		path = resolved
	}
	lock := flock.New(path + ".lock")
	locked, err := lock.TryLock()
	if err != nil {
		return nil, err
	}
	if !locked {
		return nil, errors.New("database is already open by another emulator process")
	}
	defer func() {
		if d.db == nil {
			_ = lock.Close()
		}
	}()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err = db.Exec("PRAGMA busy_timeout=5000; PRAGMA journal_mode=WAL; PRAGMA foreign_keys=ON; PRAGMA synchronous=FULL"); err != nil {
		db.Close()
		return nil, err
	}
	if err = os.Chmod(path, 0600); err != nil {
		db.Close()
		return nil, err
	}
	if err = migrate(db); err != nil {
		db.Close()
		return nil, err
	}
	snapshot, err := loadRecords(db)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		db.Close()
		return nil, err
	}
	if err == nil {
		if snapshot.Organization != d.configured {
			db.Close()
			return nil, errors.New("database belongs to another organization")
		}
		if err = d.restoreLocked(snapshot); err != nil {
			db.Close()
			return nil, err
		}
	}
	d.db = db
	initial, err := d.encodeState()
	if err != nil {
		d.db = nil
		db.Close()
		return nil, err
	}
	if err = d.commitState(context.Background(), initial); err != nil {
		d.db = nil
		db.Close()
		return nil, err
	}
	d.processLock = lock
	d.deliveryStop = make(chan struct{})
	d.deliveryDone = make(chan struct{})
	go d.runPendingDeliveries()
	return d, nil
}

func migrate(db *sql.DB) error {
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version > 5 {
		return fmt.Errorf("unsupported database schema version %d", version)
	}
	if version < 3 {
		if err := migrateRecords(db, version); err != nil {
			return err
		}
	}
	if version < 4 {
		if err := migrateAuthTable(db, 4, `CREATE TABLE oidc_state (
			issuer TEXT NOT NULL, name TEXT NOT NULL, payload BLOB NOT NULL,
			PRIMARY KEY (issuer, name)
		)`); err != nil {
			return err
		}
	}
	if version < 5 {
		return migrateAuthTable(db, 5, `CREATE TABLE dwd_grants (
			client_id TEXT PRIMARY KEY NOT NULL, grant_json BLOB NOT NULL
		)`)
	}
	return nil
}

func migrateAuthTable(db *sql.DB, version int, schema string) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(schema); err != nil {
		return err
	}
	if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version=%d", version)); err != nil {
		return err
	}
	return tx.Commit()
}

func migrateRecords(db *sql.DB, version int) error {
	if version == 1 {
		var legacy int
		if err := db.QueryRow("SELECT count(*) FROM outbox WHERE state <> 'sync'").Scan(&legacy); err != nil {
			return err
		}
		if legacy > 0 {
			return errors.New("schema 1 has pending notices without event payloads; drain them with the previous version or reset disposable state before upgrading")
		}
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	statements := []string{}
	if version == 0 {
		statements = append(statements, []string{
			"CREATE TABLE state (organization TEXT PRIMARY KEY, payload TEXT NOT NULL)",
			"CREATE TABLE outbox (id INTEGER PRIMARY KEY AUTOINCREMENT, organization TEXT NOT NULL REFERENCES state(organization) ON DELETE CASCADE, channel_id TEXT NOT NULL, state TEXT NOT NULL, number INTEGER NOT NULL)",
			"CREATE INDEX outbox_organization ON outbox (organization, id)",
		}...)
	}
	if version < 2 {
		statements = append(statements, "ALTER TABLE outbox ADD COLUMN generation TEXT NOT NULL DEFAULT ''", "ALTER TABLE outbox ADD COLUMN payload TEXT", "ALTER TABLE outbox ADD COLUMN attempts INTEGER NOT NULL DEFAULT 0", "ALTER TABLE outbox ADD COLUMN next_attempt_at INTEGER NOT NULL DEFAULT 0", "CREATE INDEX outbox_due ON outbox (organization,next_attempt_at,id)", "PRAGMA user_version=2")
	}
	for _, stmt := range statements {
		if _, err := tx.Exec(stmt); err != nil {
			return err
		}
	}
	if err := createRecordSchema(tx); err != nil {
		return err
	}
	rows, err := tx.Query("SELECT organization,payload FROM state")
	if err != nil {
		return err
	}
	var snapshots []stateSnapshot
	for rows.Next() {
		var org, raw string
		if err := rows.Scan(&org, &raw); err != nil {
			rows.Close()
			return err
		}
		var snapshot stateSnapshot
		if err := json.Unmarshal([]byte(raw), &snapshot); err != nil {
			rows.Close()
			return err
		}
		if err := validateSnapshot(snapshot, org); err != nil {
			rows.Close()
			return err
		}
		snapshots = append(snapshots, snapshot)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if len(snapshots) > 1 {
		return errors.New("database contains multiple organizations")
	}
	for _, snapshot := range snapshots {
		if err := persistRecords(context.Background(), tx, snapshot); err != nil {
			return err
		}
	}
	for _, statement := range []string{
		"CREATE TABLE outbox_v3 (id INTEGER PRIMARY KEY AUTOINCREMENT, organization TEXT NOT NULL REFERENCES organizations(organization) ON DELETE CASCADE, channel_id TEXT NOT NULL, state TEXT NOT NULL, number INTEGER NOT NULL, generation TEXT NOT NULL DEFAULT '', payload TEXT, attempts INTEGER NOT NULL DEFAULT 0, next_attempt_at INTEGER NOT NULL DEFAULT 0)",
		"INSERT INTO outbox_v3 SELECT id,organization,channel_id,state,number,generation,payload,attempts,next_attempt_at FROM outbox",
		"DROP TABLE outbox", "DROP TABLE state", "ALTER TABLE outbox_v3 RENAME TO outbox",
		"CREATE INDEX outbox_organization ON outbox (organization,id)", "CREATE INDEX outbox_due ON outbox (organization,next_attempt_at,id)", "PRAGMA user_version=3",
	} {
		if _, err := tx.Exec(statement); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (d *Directory) Close() error {
	if d.db == nil {
		return nil
	}
	d.closeOnce.Do(func() {
		close(d.deliveryStop)
		<-d.deliveryDone
		d.closeErr = d.db.Close()
		if d.processLock != nil {
			d.closeErr = errors.Join(d.closeErr, d.processLock.Close())
		}
	})
	return d.closeErr
}

// PersistedHTTP commits a successful mutating request before its response is
// visible. The request lock serializes mutation, snapshot, and rollback.
func (d *Directory) PersistedHTTP(next http.Handler) http.Handler {
	return d.workspaceHTTP(next, nil, true)
}

// GuardedHTTP serializes authorization with the operation and any SQLite
// commit. Rejected requests never enter the snapshot/mutation/outbox path.
func (d *Directory) GuardedHTTP(next http.Handler, guard func(http.ResponseWriter, *http.Request) bool) http.Handler {
	return d.workspaceHTTP(next, guard, true)
}

// SerializedHTTP uses the same lock for independent auth control and token
// exchange operations. Their records are not part of Workspace snapshots.
func (d *Directory) SerializedHTTP(next http.Handler) http.Handler {
	return d.workspaceHTTP(next, nil, false)
}

func (d *Directory) workspaceHTTP(next http.Handler, guard func(http.ResponseWriter, *http.Request) bool, persist bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.requestMu.Lock()
		defer d.requestMu.Unlock()
		if d.storageErr != nil {
			writeError(w, errors.New("state unavailable after rollback failure"))
			return
		}
		if guard != nil && !guard(w, r) {
			return
		}
		if !persist || d.db == nil || r.Method == http.MethodGet || r.Method == http.MethodHead {
			next.ServeHTTP(w, r)
			return
		}
		before, err := d.encodeState()
		if err != nil {
			writeError(w, err)
			return
		}
		buffer := &responseBuffer{headers: make(http.Header)}
		next.ServeHTTP(buffer, r)
		if buffer.status >= 400 {
			if err := d.loadState(before); err != nil {
				d.storageErr = err
				slog.Error("state rollback failed", "error", err)
				writeError(w, err)
				return
			}
			buffer.flush(w)
			return
		}
		after, err := d.encodeState()
		if err == nil {
			err = d.commitState(r.Context(), after)
		}
		if err != nil {
			if rollbackErr := d.loadState(before); rollbackErr != nil {
				d.storageErr = rollbackErr
				slog.Error("state rollback failed", "error", rollbackErr)
			}
			writeError(w, fmt.Errorf("state commit failed: %w", err))
			return
		}
		d.mu.Lock()
		d.pending = nil
		d.resetOutbox = false
		d.mu.Unlock()
		buffer.flush(w)
	})
}

type responseBuffer struct {
	headers http.Header
	body    bytes.Buffer
	status  int
}

func (b *responseBuffer) Header() http.Header { return b.headers }
func (b *responseBuffer) WriteHeader(status int) {
	if b.status == 0 {
		b.status = status
	}
}
func (b *responseBuffer) Write(p []byte) (int, error) {
	if b.status == 0 {
		b.status = 200
	}
	return b.body.Write(p)
}
func (b *responseBuffer) flush(w http.ResponseWriter) {
	for k, values := range b.headers {
		for _, value := range values {
			w.Header().Add(k, value)
		}
	}
	if b.status == 0 {
		b.status = 200
	}
	w.WriteHeader(b.status)
	_, _ = w.Write(b.body.Bytes())
}

func (d *Directory) commitState(ctx context.Context, raw []byte) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var snapshot stateSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return err
	}
	if err := persistRecords(ctx, tx, snapshot); err != nil {
		return err
	}
	d.mu.Lock()
	pending := append([]pendingNotice(nil), d.pending...)
	resetOutbox := d.resetOutbox
	d.mu.Unlock()
	if resetOutbox {
		if _, err = tx.ExecContext(ctx, "DELETE FROM outbox WHERE organization=?", d.configured); err != nil {
			return err
		}
	}
	for _, notice := range pending {
		payload, marshalErr := json.Marshal(notice.Body)
		if marshalErr != nil {
			return marshalErr
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO outbox (organization,channel_id,state,number,generation,payload) VALUES (?,?,?,?,?,?)", d.configured, notice.ChannelID, notice.State, notice.Number, notice.Generation, string(payload)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ServeStateFixturesHTTP provides local JSON seed/reset/export fixtures. It is
// intentionally outside the Google API namespace.
func (d *Directory) ServeStateFixturesHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/_floci/state" {
		writeError(w, missing("fixture route not found"))
		return
	}
	switch r.Method {
	case http.MethodGet:
		raw, err := d.encodeState()
		if err != nil {
			writeError(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(raw)
	case http.MethodPost:
		var s stateSnapshot
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&s); err != nil {
			writeError(w, bad("invalid state fixture"))
			return
		}
		var extra any
		if err := decoder.Decode(&extra); err != io.EOF {
			writeError(w, bad("multiple JSON values in state fixture"))
			return
		}
		if s.Version != 1 || s.Organization != d.configured {
			writeError(w, bad("fixture organization or version mismatch"))
			return
		}
		d.mu.Lock()
		empty := len(d.groups) == 0 && len(d.users) == 0 && len(d.orgUnits) == 0 && len(d.transfers) == 0 && len(d.spreadsheets) == 0 && len(d.activities) == 0 && len(d.watches) == 0 && len(d.driveFiles) == 0 && len(d.calendarEvents) == 0
		if !empty && r.URL.Query().Get("reset") != "true" {
			d.mu.Unlock()
			writeError(w, conflict("state is not empty; use reset=true"))
			return
		}
		if err := d.restoreLocked(s); err != nil {
			d.mu.Unlock()
			writeError(w, bad(err.Error()))
			return
		}
		if d.db == nil {
			for _, watch := range d.watches {
				d.startMemoryWatchLocked(watch)
			}
		}
		d.resetOutbox = true
		d.mu.Unlock()
		writeJSON(w, 200, object{"imported": true})
	default:
		writeError(w, missing("fixture route not found"))
	}
}

func (d *Directory) runPendingDeliveries() {
	defer close(d.deliveryDone)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-d.deliveryStop:
			return
		case <-ticker.C:
			d.deliverOnePending()
		}
	}
}

func (d *Directory) deliverOnePending() {
	d.requestMu.Lock()
	if d.storageErr != nil {
		d.requestMu.Unlock()
		return
	}
	var id int64
	var channelID, state, generation string
	var number uint64
	var attempts int
	var payload sql.NullString
	err := d.db.QueryRow(`SELECT o.id,o.channel_id,o.state,o.number,o.generation,o.payload,o.attempts
	FROM outbox o WHERE o.organization=? AND o.next_attempt_at<=?
	AND NOT EXISTS (SELECT 1 FROM outbox previous WHERE previous.organization=o.organization AND previous.channel_id=o.channel_id AND previous.generation=o.generation AND previous.id<o.id)
	ORDER BY o.id LIMIT 1`, d.configured, time.Now().UnixMilli()).Scan(&id, &channelID, &state, &number, &generation, &payload, &attempts)
	if err != nil {
		d.requestMu.Unlock()
		if !errors.Is(err, sql.ErrNoRows) {
			slog.Error("outbox read failed", "error", err)
		}
		return
	}
	d.mu.RLock()
	watch := d.watches[channelID]
	valid := watch != nil && watch.active.Load() && watch.expires.After(time.Now()) && (watch.generation == generation || generation == "" && watch.generation == "legacy:"+channelID)
	var channel object
	var expires time.Time
	if valid {
		channel = clone(watch.channel)
		expires = watch.expires
	}
	d.mu.RUnlock()
	if !valid {
		_, err = d.db.Exec("DELETE FROM outbox WHERE id=?", id)
		d.requestMu.Unlock()
		if err != nil {
			slog.Error("outbox cancellation failed", "error", err)
		}
		return
	}
	var body object
	if payload.Valid && payload.String != "" {
		if err = json.Unmarshal([]byte(payload.String), &body); err != nil {
			d.requestMu.Unlock()
			slog.Error("outbox payload invalid", "id", id, "error", err)
			return
		}
	}
	// Never hold the request lock during a callback. Consumers commonly read
	// current API state synchronously while handling a notification.
	d.requestMu.Unlock()
	outcome := d.sendNotice(channel, expires, notice{state: state, number: number, body: body})
	if outcome == deliveryComplete {
		_, err = d.db.Exec("DELETE FROM outbox WHERE id=?", id)
	} else {
		delay := min(time.Duration(1<<min(attempts, 5))*250*time.Millisecond, 5*time.Second)
		_, err = d.db.Exec("UPDATE outbox SET attempts=attempts+1,next_attempt_at=? WHERE id=?", time.Now().Add(delay).UnixMilli(), id)
	}
	if err != nil {
		slog.Error("outbox acknowledgement failed", "error", err)
	}
}
