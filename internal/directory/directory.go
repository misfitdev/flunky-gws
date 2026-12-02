package directory

import (
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/misfitdev/floci-gws/internal/callback"
	"github.com/misfitdev/floci-gws/internal/responsefields"
)

type object = map[string]any

type record struct {
	data               object
	domain             string
	customer           string
	aliases            []string
	deleted            bool
	members            map[string]*record
	photo              object
	settings           object
	settingsNormalized bool
	// credentialEpoch advances whenever a user stops being an active sign-in
	// subject, so delegated tokens issued earlier stay invalid if the user is
	// later reactivated.
	credentialEpoch uint64
	labels          map[string]string
	createdAt       string
	updatedAt       string
}

type ref struct{ kind, id string }

// Directory uses one lock domain for resource and identity invariants.
type Directory struct {
	mu          sync.RWMutex
	requestMu   sync.Mutex
	db          *sql.DB
	durableRows *recordRows // published after SQLite commit under requestMu
	pending     []pendingNotice
	resetOutbox bool
	// inRequest holds memory-mode notices in pending until the request succeeds.
	inRequest bool
	// skipMemoryRollback trades failed-request atomicity in memory mode for
	// avoiding a full-state snapshot on every write.
	skipMemoryRollback bool
	// importGeneration counts successful state imports in this process. It is
	// not part of snapshots, so an import cannot rewind it; delegated tokens
	// bind to it because an import can restore an older credentialEpoch.
	importGeneration uint64
	// importPending defers the importGeneration increment until the request
	// that imported state commits; a failed import must not revoke tokens.
	importPending  bool
	deliveryStop   chan struct{}
	deliveryDone   chan struct{}
	processLock    io.Closer
	storageErr     error
	closeOnce      sync.Once
	closeErr       error
	next           uint64
	primary        string
	configured     string
	groups         map[string]*record
	users          map[string]*record
	emails         map[string]ref
	orgUnits       map[string]map[string]*record
	activities     []auditRecord
	auditSeq       uint64
	transfers      map[string]object
	driveFiles     map[string]object
	calendarEvents map[string]object
	spreadsheets   map[string]*spreadsheetRecord
	watches        map[string]*watchRegistration
	watchWorkers   sync.WaitGroup
	watchesClosed  bool
	deliveryClient *http.Client
}

func New() *Directory {
	return &Directory{
		groups: make(map[string]*record), users: make(map[string]*record),
		emails: make(map[string]ref), orgUnits: make(map[string]map[string]*record),
		watches: make(map[string]*watchRegistration), deliveryClient: callback.NewWebhookClient(),
		transfers: make(map[string]object), driveFiles: make(map[string]object), calendarEvents: make(map[string]object),
		spreadsheets: make(map[string]*spreadsheetRecord),
	}
}

// NewForDomain binds a runtime store to one Workspace organization. New remains
// available for isolated protocol tests that intentionally vary domains.
func NewForDomain(domain string) (*Directory, error) {
	domain = strings.ToLower(strings.TrimSpace(domain))
	if domain == "" || strings.ContainsAny(domain, "/@ ") {
		return nil, bad("invalid organization domain")
	}
	if _, _, err := email("probe@" + domain); err != nil {
		return nil, bad("invalid organization domain")
	}
	d := New()
	d.primary = domain
	d.configured = domain
	return d, nil
}

type apiError struct {
	status       int
	reason, text string
	location     string
	locationType string
	googleStatus string
}

func (e *apiError) Error() string { return e.text }
func bad(text string) error       { return &apiError{status: 400, reason: "invalid", text: text} }
func missing(text string) error   { return &apiError{status: 404, reason: "notFound", text: text} }
func conflict(text string) error  { return &apiError{status: 409, reason: "duplicate", text: text} }
func cycle(text string) error {
	return &apiError{status: 412, reason: "conditionNotMet", text: text, location: "If-Match", locationType: "header"}
}

func writeError(w http.ResponseWriter, err error) {
	var ae *apiError
	if !errors.As(err, &ae) {
		ae = &apiError{status: 500, reason: "internalError", text: "internal error"}
	}
	detail := object{"domain": "global", "reason": ae.reason, "message": ae.text}
	if ae.location != "" {
		detail["location"] = ae.location
		detail["locationType"] = ae.locationType
	}
	body := object{
		"code": ae.status, "message": ae.text,
		"errors": []object{detail},
	}
	if ae.googleStatus != "" {
		body["status"] = ae.googleStatus
	}
	writeJSON(w, ae.status, object{"error": body})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func decode(r *http.Request) (object, error) {
	defer r.Body.Close()
	limited := &io.LimitedReader{R: r.Body, N: maxWorkspaceBody + 1}
	d := json.NewDecoder(limited)
	var value object
	if err := d.Decode(&value); err != nil || value == nil {
		return nil, bad("invalid JSON body")
	}
	var extra any
	err := d.Decode(&extra)
	if limited.N == 0 {
		return nil, bad("JSON body exceeds size limit")
	}
	if err != io.EOF {
		return nil, bad("multiple JSON values")
	}
	return value, nil
}

func clone(value object) object {
	encoded, _ := json.Marshal(value)
	var out object
	_ = json.Unmarshal(encoded, &out)
	return out
}

func merge(dst, src object) {
	for k, v := range src {
		if v == nil {
			delete(dst, k)
			continue
		}
		if nested, ok := v.(map[string]any); ok {
			old, _ := dst[k].(map[string]any)
			if old == nil {
				old = object{}
			}
			merge(old, nested)
			dst[k] = old
		} else {
			dst[k] = v
		}
	}
}

func str(m object, k string) string { s, _ := m[k].(string); return s }

func email(s string) (string, string, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	address, err := mail.ParseAddress(s)
	if err != nil || address.Address != s || strings.Count(s, "@") != 1 {
		return "", "", bad("invalid email")
	}
	domain := strings.SplitN(s, "@", 2)[1]
	if domain == "" {
		return "", "", bad("invalid email")
	}
	return s, domain, nil
}

func (d *Directory) id() string              { d.next++; return strconv.FormatUint(d.next, 10) }
func customer(domain string) string          { return "C-" + domain }
func etag(id string, revision uint64) string { return fmt.Sprintf("\"%s-%d\"", id, revision) }

func (d *Directory) lookup(kind, key string) (*record, error) {
	items := d.groups
	if kind == "user" {
		items = d.users
	}
	if r := items[key]; r != nil && !r.deleted {
		return r, nil
	}
	if owner, ok := d.emails[strings.ToLower(key)]; ok && owner.kind == kind {
		if r := items[owner.id]; r != nil && !r.deleted {
			return r, nil
		}
	}
	return nil, missing("Resource Not Found: " + kind + "Key")
}

func (d *Directory) reserve(address string, owner ref) error {
	if _, ok := d.emails[address]; ok {
		return conflict("email already exists")
	}
	d.emails[address] = owner
	return nil
}

func (d *Directory) tenant(q url.Values, kind string) (string, error) {
	if domain := strings.ToLower(q.Get("domain")); domain != "" {
		if d.configured != "" && domain != d.configured {
			return "", bad("unknown organization domain")
		}
		return domain, nil
	}
	if c := q.Get("customer"); c != "" {
		if c == "my_customer" {
			return d.primary, nil
		}
		if strings.HasPrefix(c, "C-") {
			domain := strings.TrimPrefix(c, "C-")
			if d.configured != "" && domain != d.configured {
				return "", bad("unknown customer")
			}
			return domain, nil
		}
		return "", bad("unknown customer")
	}
	return "", bad(kind + " list requires customer or domain")
}

func page(items []object, q url.Values, defaultLimit int) ([]object, string, error) {
	limit := defaultLimit
	maximum := 200
	if defaultLimit == 100 {
		maximum = 500
	}
	if raw := q.Get("maxResults"); raw != "" {
		var err error
		limit, err = strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > maximum {
			return nil, "", bad("invalid maxResults")
		}
	}
	start := 0
	if token := q.Get("pageToken"); token != "" {
		decoded, err := base64.RawURLEncoding.DecodeString(token)
		if err != nil {
			return nil, "", bad("invalid pageToken")
		}
		start, err = strconv.Atoi(string(decoded))
		if err != nil || start < 0 || start > len(items) {
			return nil, "", bad("invalid pageToken")
		}
	}
	end := min(start+limit, len(items))
	next := ""
	if end < len(items) {
		next = base64.RawURLEncoding.EncodeToString([]byte(strconv.Itoa(end)))
	}
	return items[start:end], next, nil
}

func sortItems(items []object, key string, descending bool) {
	slices.SortFunc(items, func(a, b object) int {
		v := strings.Compare(strings.ToLower(str(a, key)), strings.ToLower(str(b, key)))
		if v == 0 {
			v = strings.Compare(str(a, "id"), str(b, "id"))
		}
		if descending {
			return -v
		}
		return v
	})
}

func now() string { return time.Now().UTC().Format(time.RFC3339Nano) }

func (d *Directory) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.Trim(r.URL.EscapedPath(), "/"), "/")
	if len(parts) < 4 {
		writeError(w, missing("route not found"))
		return
	}
	for i, part := range parts {
		key, err := url.PathUnescape(part)
		if err != nil {
			writeError(w, bad("invalid path encoding"))
			return
		}
		parts[i] = key
	}
	if parts[0] != "admin" || parts[1] != "directory" || parts[2] != "v1" {
		writeError(w, missing("route not found"))
		return
	}
	if err := responseFormat(r, "media", "proto"); err != nil {
		writeError(w, err)
		return
	}
	parts = parts[3:]
	var result any
	var status int
	var err error
	switch parts[0] {
	case "groups":
		result, status, err = d.groupsRoute(r, parts[1:])
	case "users":
		result, status, err = d.usersRoute(r, parts[1:])
	case "users:createGuest":
		if len(parts) == 1 && r.Method == http.MethodPost {
			result, status, err = d.locked(func() (any, int, error) { return d.insertGuest(r) })
		} else {
			err = missing("route not found")
		}
	case "customer":
		result, status, err = d.orgUnitsRoute(r, parts[1:])
	case "channels":
		if len(parts) == 2 && parts[1] == "stop" && r.Method == http.MethodPost {
			result, status, err = d.locked(func() (any, int, error) { return d.stopChannel(r, "directory") })
		} else {
			err = missing("route not found")
		}
	default:
		err = missing("route not found")
	}
	var routeErr *apiError
	if errors.As(err, &routeErr) && routeErr.status == http.StatusNotFound && routeErr.text == "route not found" && responsefields.Documented(r.Method, r.URL.EscapedPath()) {
		err = unsupported("this Directory method is not implemented")
	}
	if err != nil {
		writeError(w, err)
		return
	}
	if status == http.StatusNoContent {
		w.WriteHeader(status)
		return
	}
	writeJSON(w, status, result)
}

func (d *Directory) locked(fn func() (any, int, error)) (any, int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return fn()
}

// DisableMemoryRollback stops memory mode from snapshotting state before each
// write. A failed write can then leave partial changes; its notices are still
// discarded. SQLite mode always snapshots.
func (d *Directory) DisableMemoryRollback() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.skipMemoryRollback = true
}
