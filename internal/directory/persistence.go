package directory

import (
	"cmp"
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
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gofrs/flock"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/misfitdev/floci-gws/internal/callback"
)

type pendingNotice struct {
	ChannelID  string `json:"channelId"`
	State      string `json:"state"`
	Number     uint64 `json:"number"`
	Generation string `json:"generation"`
	Body       object `json:"body,omitempty"`
}

const maxWatchSequence = math.MaxInt64

type storedRecord struct {
	Data               object                   `json:"data"`
	Domain             string                   `json:"domain"`
	Customer           string                   `json:"customer"`
	Aliases            []string                 `json:"aliases"`
	Deleted            bool                     `json:"deleted"`
	Members            map[string]*storedRecord `json:"members"`
	Photo              object                   `json:"photo"`
	Settings           object                   `json:"settings"`
	SettingsNormalized bool                     `json:"settingsNormalized,omitempty"`
	CredentialEpoch    uint64                   `json:"credentialEpoch,omitempty"`
	Labels             map[string]string        `json:"labels"`
	CreatedAt          string                   `json:"createdAt,omitempty"`
	UpdatedAt          string                   `json:"updatedAt,omitempty"`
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
	return &storedRecord{Data: r.data, Domain: r.domain, Customer: r.customer, Aliases: r.aliases, Deleted: r.deleted, Members: m,
		Photo: r.photo, Settings: r.settings, SettingsNormalized: r.settingsNormalized, CredentialEpoch: r.credentialEpoch, Labels: r.labels, CreatedAt: r.createdAt, UpdatedAt: r.updatedAt}
}

func restoreRecord(s *storedRecord) *record {
	if s == nil {
		return nil
	}
	m := make(map[string]*record, len(s.Members))
	for id, member := range s.Members {
		m[id] = restoreRecord(member)
	}
	// Older groups have no marker. Fresh defaults are NONE for the legacy
	// permission and OWNERS_AND_MANAGERS for the current one.
	normalized := s.SettingsNormalized || s.Settings != nil &&
		(str(s.Settings, "whoCanMarkFavoriteReplyOnOwnTopic") != "NONE" || str(s.Settings, "whoCanAssistContent") == "NONE")
	return &record{data: s.Data, domain: s.Domain, customer: s.Customer, aliases: s.Aliases, deleted: s.Deleted, members: m,
		photo: s.Photo, settings: s.Settings, settingsNormalized: normalized, credentialEpoch: s.CredentialEpoch, labels: s.Labels, createdAt: s.CreatedAt, updatedAt: s.UpdatedAt}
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

func (d *Directory) restoreLocked(s stateSnapshot, strict bool) error {
	if err := validateSnapshot(s, d.configured, strict); err != nil {
		return err
	}
	d.restoreSnapshotLocked(s, false)
	return nil
}

// restoreSnapshotLocked applies a snapshot without validation. Use it only for
// snapshots this process encoded itself. rollback keeps live memory watches
// whose registration is unchanged; any other restore rebuilds them.
func (d *Directory) restoreSnapshotLocked(s stateSnapshot, rollback bool) {
	d.importPending = false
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
		identity, _ := a.Data["id"].(map[string]any)
		sequence, _ := strconv.ParseUint(str(identity, "uniqueQualifier"), 10, 64)
		d.activities = append(d.activities, auditRecord{a.Data, a.Name, a.Domain, a.ResourceID, a.UserID, a.At, sequence})
	}
	// Activity listing and page tokens rely on sequence order.
	slices.SortFunc(d.activities, func(a, b auditRecord) int { return cmp.Compare(a.sequence, b.sequence) })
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
	// A memory-mode rollback keeps unchanged live watches so their workers and
	// already-queued notices survive. A registration's channel, filters, and
	// expiry never change after registration, and runWatch reads them without
	// the state lock, so only the sequence is restored. stopWatchLocked deletes
	// by channel ID, so stop the others before rebuilding the map.
	kept := map[string]*watchRegistration{}
	for id, watch := range d.watches {
		if stored, ok := s.Watches[id]; ok && rollback && d.db == nil && watch.active.Load() && watch.generation == stored.Generation {
			kept[id] = watch
			continue
		}
		d.stopWatchLocked(watch)
	}
	d.watches = make(map[string]*watchRegistration, len(s.Watches))
	for id, w := range s.Watches {
		if watch := kept[id]; watch != nil {
			watch.sequence = w.Sequence
			d.watches[id] = watch
			continue
		}
		watch := &watchRegistration{channel: w.Channel, kind: w.Kind, application: w.Application, userKey: w.UserKey, eventName: w.EventName, event: w.Event, domain: w.Domain, customerID: w.CustomerID, resourceID: w.ResourceID, userID: w.UserID, groupIDFilter: w.GroupIDFilter, filterResourceID: w.FilterResourceID, filterParameter: w.FilterParameter, sequence: w.Sequence, expires: w.Expires, generation: w.Generation}
		if watch.generation == "" {
			watch.generation = "legacy:" + id
		}
		watch.active.Store(true)
		d.watches[id] = watch
		if d.db == nil && !d.watchesClosed {
			d.startMemoryWatchLocked(watch)
		}
	}
	d.pending = nil
	d.resetOutbox = false
}

// validateSnapshot checks storage invariants. strict adds rules introduced for
// POST /_floci/state; earlier releases persisted state that fails them, so
// startup, migration, and commits of loaded state apply only the base rules.
func validateSnapshot(s stateSnapshot, organization string, strict bool) error {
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
		ids := make(map[string]bool, len(units))
		for path, unit := range units {
			if unit == nil || unit.Customer != customerID {
				return errors.New("invalid organization unit")
			}
			id := str(unit.Data, "orgUnitId")
			if id == "" || ids[id] || cleanOrgPath(path) != path || str(unit.Data, "orgUnitPath") != path {
				return fmt.Errorf("invalid organizational unit identity or path %q", path)
			}
			ids[id] = true
			markID(id)
		}
		for path, unit := range units {
			if parent := str(unit.Data, "parentOrgUnitId"); strict && parent != "" && !ids[parent] {
				return fmt.Errorf("organizational unit %q has a missing parent; omit parentOrgUnitId for top-level units", path)
			}
		}
	}
	for id, user := range s.Users {
		if path := str(user.Data, "orgUnitPath"); strict && !user.Deleted && path != "" && path != "/" && s.OrgUnits[user.Customer][path] == nil {
			return fmt.Errorf("user %q organizational unit is missing", id)
		}
	}
	for id, watch := range s.Watches {
		if watch.Sequence > maxWatchSequence {
			return fmt.Errorf("channel %q sequence exceeds storage range", id)
		}
		if watch.GroupIDFilter != "" || watch.FilterResourceID != "" && watch.FilterParameter == "" {
			return errors.New("legacy watch uses unimplemented target-resource filtering; stop and recreate that channel before upgrading")
		}
		target, err := url.Parse(str(watch.Channel, "address"))
		token, _ := watch.Channel["token"].(string)
		headers := !strict || channelHeaderValue(id) && len(token) <= 256 && channelHeaderValue(token)
		if str(watch.Channel, "id") != id || id == "" || len(id) > 64 || !headers || err != nil || !callback.Allowed(target) {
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
			if item == nil || strict && str(item, "id") != id || s.Users[str(item, "ownerUserId")] == nil {
				return errors.New("missing fixture owner")
			}
		}
	}
	// Transfers silently skip fixtures whose eligibility fields are not
	// booleans, so reject them here rather than report a COMPLETED no-op.
	// Optional flags may be absent: earlier versions imported fixtures without
	// them and the transfer treats absence as false.
	boolFields := func(item object, required, optional []string) (string, bool) {
		for _, key := range required {
			if _, ok := item[key].(bool); !ok {
				return key, false
			}
		}
		for _, key := range optional {
			if value, present := item[key]; present {
				if _, ok := value.(bool); !ok {
					return key, false
				}
			}
		}
		return "", true
	}
	for id, file := range s.DriveFiles {
		if key, ok := boolFields(file, []string{"shared"}, []string{"failTransfer"}); strict && !ok {
			return fmt.Errorf("drive file %q has an invalid %s", id, key)
		}
	}
	for id, event := range s.CalendarEvents {
		if _, err := time.Parse(time.RFC3339, str(event, "startTime")); err != nil {
			return fmt.Errorf("calendar event %q has an invalid startTime", id)
		}
		if key, ok := boolFields(event, []string{"private", "primaryCalendar", "hasGuestOrResource"}, []string{"hasResource", "resourceReleased", "failTransfer"}); strict && !ok {
			return fmt.Errorf("calendar event %q has an invalid %s", id, key)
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
			if tab == nil || tab.id < 0 || tab.id > math.MaxInt32 || tabIDs[tab.id] || tab.title == "" || titles[strings.ToLower(tab.title)] {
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
				if !ok || chartID < 0 || chartID > math.MaxInt32 || chartIDs[chartID] {
					return errors.New("invalid chart identity")
				}
				chartIDs[chartID] = true
				largestChart = max(largestChart, chartID)
			}
		}
		if sheet.nextTabID <= largestTab || sheet.nextChartID <= largestChart ||
			sheet.nextTabID > math.MaxInt32+1 || sheet.nextChartID > math.MaxInt32+1 {
			return errors.New("spreadsheet ID counter is outside the valid range")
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
	d.restoreSnapshotLocked(s, true)
	return nil
}

// OpenForDomain opens one organization's durable state. The database directory
// must be writable by the server UID, including SQLite journal files.
func OpenForDomain(domain, path string) (*Directory, error) {
	return OpenForDomainContext(context.Background(), domain, path)
}

// OpenForDomainContext initializes durable state using the server startup context.
func OpenForDomainContext(ctx context.Context, domain, path string) (*Directory, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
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
	d.db = db
	if err := d.initializeSQLiteWithRetry(ctx, path); err != nil {
		d.db = nil
		return nil, errors.Join(err, db.Close())
	}
	d.processLock = lock
	d.deliveryStop = make(chan struct{})
	d.deliveryDone = make(chan struct{})
	go d.runPendingDeliveries()
	return d, nil
}

// SQLite's busy handler can outwait context cancellation. Retry short
// waits while holding the process lock, then restore the normal runtime wait.
func (d *Directory) initializeSQLiteWithRetry(ctx context.Context, path string) error {
	var busySince time.Time
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := d.initializeSQLite(ctx, path)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var status *sqlite.Error
		if !errors.As(err, &status) || status.Code()&0xff != sqlite3.SQLITE_BUSY {
			return err
		}
		if busySince.IsZero() {
			busySince = time.Now()
		}
		if time.Since(busySince) >= 5*time.Second {
			return err
		}
		// A failed COMMIT can leave a transaction on the driver connection.
		d.db.SetMaxIdleConns(0)
		d.db.SetMaxIdleConns(1)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func (d *Directory) initializeSQLite(ctx context.Context, path string) error {
	if _, err := d.db.ExecContext(ctx, "PRAGMA busy_timeout=100; PRAGMA journal_mode=WAL; PRAGMA foreign_keys=ON; PRAGMA synchronous=FULL"); err != nil {
		return err
	}
	if err := os.Chmod(path, 0600); err != nil {
		return err
	}
	if err := migrate(ctx, d.db); err != nil {
		return err
	}
	snapshot, err := loadRecords(ctx, d.db)
	switch {
	case err == nil:
		if snapshot.Organization != d.configured {
			return errors.New("database belongs to another organization")
		}
		if err := d.restoreLocked(snapshot, false); err != nil {
			return err
		}
	case !errors.Is(err, sql.ErrNoRows):
		return err
	}
	initial, err := d.encodeState()
	if err != nil {
		return err
	}
	if err := d.commitState(ctx, initial); err != nil {
		return err
	}
	_, err = d.db.ExecContext(ctx, "PRAGMA busy_timeout=5000")
	return err
}

func migrate(ctx context.Context, db *sql.DB) error {
	var version int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version > 5 {
		return fmt.Errorf("unsupported database schema version %d", version)
	}
	if version < 3 {
		if err := migrateRecords(ctx, db, version); err != nil {
			return err
		}
	}
	if version < 4 {
		if err := migrateAuthTable(ctx, db, 4, `CREATE TABLE oidc_state (
			issuer TEXT NOT NULL, name TEXT NOT NULL, payload BLOB NOT NULL,
			PRIMARY KEY (issuer, name)
		)`); err != nil {
			return err
		}
	}
	if version < 5 {
		return migrateAuthTable(ctx, db, 5, `CREATE TABLE dwd_grants (
			client_id TEXT PRIMARY KEY NOT NULL, grant_json BLOB NOT NULL
		)`)
	}
	return nil
}

func migrateAuthTable(ctx context.Context, db *sql.DB, version int, schema string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, schema); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version=%d", version)); err != nil {
		return err
	}
	return tx.Commit()
}

func migrateRecords(ctx context.Context, db *sql.DB, version int) error {
	if version == 1 {
		var legacy int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM outbox WHERE state <> 'sync'").Scan(&legacy); err != nil {
			return err
		}
		if legacy > 0 {
			return errors.New("schema 1 has pending notices without event payloads; drain them with the previous version or reset disposable state before upgrading")
		}
	}
	tx, err := db.BeginTx(ctx, nil)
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
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	if err := createRecordSchema(ctx, tx); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, "SELECT organization,payload FROM state")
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
		if err := validateSnapshot(snapshot, org, false); err != nil {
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
		var rows recordRows
		if err := persistRecords(ctx, tx, snapshot, nil, &rows); err != nil {
			return err
		}
	}
	for _, statement := range []string{
		"CREATE TABLE outbox_v3 (id INTEGER PRIMARY KEY AUTOINCREMENT, organization TEXT NOT NULL REFERENCES organizations(organization) ON DELETE CASCADE, channel_id TEXT NOT NULL, state TEXT NOT NULL, number INTEGER NOT NULL, generation TEXT NOT NULL DEFAULT '', payload TEXT, attempts INTEGER NOT NULL DEFAULT 0, next_attempt_at INTEGER NOT NULL DEFAULT 0)",
		"INSERT INTO outbox_v3 SELECT id,organization,channel_id,state,number,generation,payload,attempts,next_attempt_at FROM outbox",
		"DROP TABLE outbox", "DROP TABLE state", "ALTER TABLE outbox_v3 RENAME TO outbox",
		"CREATE INDEX outbox_organization ON outbox (organization,id)", "CREATE INDEX outbox_due ON outbox (organization,next_attempt_at,id)", "PRAGMA user_version=3",
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (d *Directory) Close() error {
	d.closeOnce.Do(func() {
		if d.db == nil {
			d.mu.Lock()
			d.watchesClosed = true
			for _, watch := range d.watches {
				d.stopWatchLocked(watch)
			}
			d.mu.Unlock()
			d.watchWorkers.Wait()
			return
		}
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
	guarded := d.workspaceHTTP(next, guard, true)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if buffersRequestBody(r) {
			response := &responseBuffer{}
			if !d.authorizeUpload(response, r, guard) {
				response.flush(w)
				return
			}
			r = bufferRequestBody(r)
		}
		// Check again under the transaction lock. The credential or its
		// subject can change while the body is arriving.
		guarded.ServeHTTP(w, r)
	})
}

func (d *Directory) authorizeUpload(w http.ResponseWriter, r *http.Request, guard func(http.ResponseWriter, *http.Request) bool) bool {
	d.requestMu.Lock()
	defer d.requestMu.Unlock()
	return d.allowWorkspaceRequest(w, r, guard)
}

// SerializedHTTP uses the same lock for independent auth control and token
// exchange operations. Their records are not part of Workspace snapshots.
func (d *Directory) SerializedHTTP(next http.Handler) http.Handler {
	return d.workspaceHTTP(next, nil, false)
}

func (d *Directory) workspaceHTTP(next http.Handler, guard func(http.ResponseWriter, *http.Request) bool, persist bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response := &responseBuffer{}
		d.serveWorkspace(response, r, next, guard, persist)
		response.flush(w)
	})
}

func (d *Directory) serveWorkspace(w *responseBuffer, r *http.Request, next http.Handler, guard func(http.ResponseWriter, *http.Request) bool, persist bool) {
	d.requestMu.Lock()
	defer d.requestMu.Unlock()
	if !d.allowWorkspaceRequest(w, r, guard) {
		return
	}
	if !persist || r.Method == http.MethodGet || r.Method == http.MethodHead {
		next.ServeHTTP(w, r)
		return
	}
	if d.db == nil && d.skipMemoryRollback {
		d.serveWithoutSnapshot(w, r, next)
		return
	}
	before, err := d.encodeState()
	if err != nil {
		writeError(w, err)
		return
	}
	d.mu.Lock()
	d.inRequest = true
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		d.inRequest = false
		d.mu.Unlock()
	}()
	restore := func() error {
		err := d.loadState(before)
		if err != nil {
			d.storageErr = err
			slog.Error("state rollback failed", "error", err)
		}
		return err
	}
	// If normal control flow is interrupted before commit, restore while
	// requestMu is still held. net/http can then handle the original panic.
	resolved := false
	defer func() {
		if !resolved {
			_ = restore()
		}
	}()
	next.ServeHTTP(w, r)
	if w.status >= 400 {
		err := restore()
		resolved = true
		if err != nil {
			*w = responseBuffer{}
			writeError(w, err)
		}
		return
	}
	if d.db != nil {
		after, err := d.encodeState()
		if err == nil {
			err = d.commitState(r.Context(), after)
		}
		if err != nil {
			_ = restore()
			resolved = true
			*w = responseBuffer{}
			writeError(w, fmt.Errorf("state commit failed: %w", err))
			return
		}
	}
	resolved = true
	d.mu.Lock()
	if d.db == nil {
		for _, notice := range d.pending {
			d.deliverMemoryLocked(notice)
		}
	}
	d.publishImportLocked(true)
	d.pending = nil
	d.resetOutbox = false
	d.mu.Unlock()
}

func (d *Directory) allowWorkspaceRequest(w http.ResponseWriter, r *http.Request, guard func(http.ResponseWriter, *http.Request) bool) bool {
	if d.storageErr != nil {
		writeError(w, errors.New("state unavailable after rollback failure"))
		return false
	}
	return guard == nil || guard(w, r)
}

func (d *Directory) commitState(ctx context.Context, raw []byte) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, err := d.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var snapshot stateSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return err
	}
	var rows recordRows
	if err := persistRecords(ctx, tx, snapshot, d.durableRows, &rows); err != nil {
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
	if err := tx.Commit(); err != nil {
		// SQLite keeps the transaction open when COMMIT fails, for example on
		// a deferred foreign key violation, but database/sql treats the Tx as
		// done. Without this the pooled connection keeps the write lock.
		_, _ = conn.ExecContext(context.WithoutCancel(ctx), "ROLLBACK")
		return err
	}
	d.durableRows = &rows
	return nil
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
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxStateBody))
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
		for id, watch := range s.Watches {
			if watch.Sequence >= maxWatchSequence {
				writeError(w, bad(fmt.Sprintf("channel %q cannot advance its sequence", id)))
				return
			}
		}
		if err := d.importState(r, s); err != nil {
			writeError(w, err)
			return
		}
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
	var number, attempts sql.NullInt64
	var payload sql.NullString
	err := d.db.QueryRow(`SELECT o.id,o.channel_id,o.state,
		CASE WHEN typeof(o.number)='integer' THEN o.number END,
		o.generation,o.payload,CASE WHEN typeof(o.attempts)='integer' THEN o.attempts END
	FROM outbox o WHERE o.organization=? AND o.next_attempt_at<=?
	AND NOT EXISTS (SELECT 1 FROM outbox previous WHERE previous.organization=o.organization AND previous.channel_id=o.channel_id AND (previous.generation=o.generation
		OR previous.generation='' AND o.generation='legacy:' || o.channel_id
		OR o.generation='' AND previous.generation='legacy:' || o.channel_id)
	AND previous.id<o.id)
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
	var invalid error
	if !number.Valid || number.Int64 < 1 || !attempts.Valid || attempts.Int64 < 0 || attempts.Int64 == math.MaxInt64 {
		invalid = errors.New("invalid notice number or attempt count")
	} else if payload.Valid && payload.String != "" {
		invalid = json.Unmarshal([]byte(payload.String), &body)
	}
	if invalid != nil {
		_, deleteErr := d.db.Exec("DELETE FROM outbox WHERE id=?", id)
		d.requestMu.Unlock()
		if deleteErr != nil {
			slog.Error("discard invalid outbox row failed", "id", id, "error", errors.Join(invalid, deleteErr))
		} else {
			slog.Error("discarded invalid outbox row", "id", id, "error", invalid)
		}
		return
	}
	// Never hold the request lock during a callback. Consumers commonly read
	// current API state synchronously while handling a notification.
	d.requestMu.Unlock()
	outcome := d.sendNotice(context.Background(), channel, expires, notice{state: state, number: uint64(number.Int64), body: body})
	if outcome == deliveryComplete {
		_, err = d.db.Exec("DELETE FROM outbox WHERE id=?", id)
	} else {
		delay := min(time.Duration(1<<min(attempts.Int64, 5))*250*time.Millisecond, 5*time.Second)
		_, err = d.db.Exec("UPDATE outbox SET attempts=attempts+1,next_attempt_at=? WHERE id=?", time.Now().Add(delay).UnixMilli(), id)
	}
	if err != nil {
		slog.Error("outbox acknowledgement failed", "error", err)
	}
}

func (d *Directory) importState(r *http.Request, s stateSnapshot) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.watchesClosed {
		return &apiError{status: http.StatusServiceUnavailable, text: "watch service is closed"}
	}
	empty := len(d.groups) == 0 && len(d.users) == 0 && len(d.orgUnits) == 0 && len(d.transfers) == 0 && len(d.spreadsheets) == 0 && len(d.activities) == 0 && len(d.watches) == 0 && len(d.driveFiles) == 0 && len(d.calendarEvents) == 0
	if !empty && r.URL.Query().Get("reset") != "true" {
		return conflict("state is not empty; use reset=true")
	}
	if err := d.restoreLocked(s, true); err != nil {
		return bad(err.Error())
	}
	d.resetOutbox = true
	if d.inRequest {
		d.importPending = true
	} else {
		d.importGeneration++
	}
	return nil
}

// serveWithoutSnapshot holds memory-mode notices until the request succeeds
// but cannot undo state changes made before a failure.
func (d *Directory) serveWithoutSnapshot(w *responseBuffer, r *http.Request, next http.Handler) {
	d.mu.Lock()
	d.inRequest = true
	d.mu.Unlock()
	succeeded := false
	defer func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		if succeeded {
			for _, notice := range d.pending {
				d.deliverMemoryLocked(notice)
			}
		}
		// Without a snapshot a failed import is not undone, so its tokens
		// must be retired either way.
		d.publishImportLocked(true)
		d.pending = nil
		d.inRequest = false
	}()
	next.ServeHTTP(w, r)
	succeeded = w.status < 400
}

// publishImportLocked applies or discards a staged state import at the end of
// a request.
func (d *Directory) publishImportLocked(committed bool) {
	if committed && d.importPending {
		d.importGeneration++
	}
	d.importPending = false
}
