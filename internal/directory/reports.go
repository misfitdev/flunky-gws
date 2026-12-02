package directory

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/misfitdev/floci-gws/internal/callback"
)

type auditRecord struct {
	data                             object
	name, domain, resourceID, userID string
	at                               time.Time
	sequence                         uint64
}

type notice struct {
	state  string
	number uint64
	body   object
}

type watchRegistration struct {
	channel                                                          object
	kind, application, userKey, eventName, event, domain, customerID string
	resourceID, userID, groupIDFilter, filterResourceID              string
	filterParameter                                                  string
	queue                                                            chan notice
	timer                                                            *time.Timer
	cancel                                                           context.CancelFunc
	active                                                           atomic.Bool
	sequence                                                         uint64
	expires                                                          time.Time
	generation                                                       string
}

// recordActivityLocked is called only after a mutation commits while d.mu is
// held. Rejected writes never reach this method. Delivery runs after the lock.
func (d *Directory) recordActivityLocked(name, category, domain, resourceID, userID, userEvent, aliasEvent string, aliasPayload ...object) {
	at := time.Now().UTC()
	var activity object
	if name != "" {
		d.auditSeq++
		eventType := category
		actorType := "SYSTEM"
		parameters := []object{{"name": "RESOURCE_ID", "value": resourceID}}
		if category == "GROUP" || category == "GROUP_MEMBER" || category == "GROUP_SETTINGS" {
			eventType = "GROUP_SETTINGS"
			if category == "GROUP" {
				actorType = "USER"
			}
			if group := d.groups[resourceID]; group != nil {
				parameters = []object{{"name": "GROUP_EMAIL", "value": str(group.data, "email")}}
				if name == "CHANGE_GROUP_NAME" {
					parameters = append(parameters, object{"name": "NEW_VALUE", "value": str(group.data, "name")})
				}
			}
		} else if category == "USER" {
			eventType = "USER_SETTINGS"
		}
		activity = object{
			"kind": "audit#activity",
			"id": object{
				"applicationName": "admin", "customerId": customer(domain),
				"time": at.Format(time.RFC3339Nano), "uniqueQualifier": strconv.FormatUint(d.auditSeq, 10),
			},
			"actor":       object{"callerType": actorType},
			"ownerDomain": domain,
			"events": []object{{
				"type": eventType, "name": name,
				"parameters": parameters,
			}},
		}
		d.activities = append(d.activities, auditRecord{data: activity, name: name, domain: domain, resourceID: resourceID, userID: userID, at: at, sequence: d.auditSeq})
	}
	for _, watch := range d.watches {
		if !watch.active.Load() || !watch.expires.After(at) {
			continue
		}
		switch watch.kind {
		case "reports":
			if name == "" || watch.application != "admin" || watch.eventName != "" && watch.eventName != name || watch.domain != "" && watch.domain != domain || watch.customerID != "" && watch.customerID != "my_customer" && watch.customerID != customer(domain) || watch.userKey != "all" && watch.userKey != "" {
				continue
			}
			if watch.filterParameter != "" && !matchesActivityParameter(activity, watch.filterParameter, watch.filterResourceID) {
				continue
			}
		case "users":
			if userEvent == "" || watch.event != "" && watch.event != userEvent || watch.domain != "" && watch.domain != domain || watch.customerID != "" && watch.customerID != customer(domain) {
				continue
			}
		case "aliases":
			if aliasEvent == "" || watch.userID != userID || watch.event != "" && watch.event != aliasEvent {
				continue
			}
		default:
			continue
		}
		state := name
		var payload object
		switch watch.kind {
		case "reports":
			payload = clone(activity)
			payload["kind"] = "admin#reports#activity"
		case "users":
			state = userEvent
			if user := d.users[userID]; user != nil {
				payload = object{"kind": "admin#directory#user", "id": userID, "primaryEmail": str(user.data, "primaryEmail"), "etag": "\"notification-" + strconv.FormatUint(d.next, 10) + "\""}
			}
		case "aliases":
			state = aliasEvent
			if len(aliasPayload) > 0 {
				payload = clone(aliasPayload[0])
			}
		}
		d.queuePayloadLocked(watch, state, payload)
	}
}

func (d *Directory) queueNoticeLocked(watch *watchRegistration, state string) {
	d.queuePayloadLocked(watch, state, nil)
}

func (d *Directory) queuePayloadLocked(watch *watchRegistration, state string, body object) {
	if watch.sequence >= maxWatchSequence {
		return
	}
	watch.sequence++
	if watch.channel["payload"] != true {
		body = nil
	}
	pending := pendingNotice{ChannelID: str(watch.channel, "id"), State: state, Number: watch.sequence, Generation: watch.generation, Body: body}
	if d.db != nil || d.inRequest {
		d.pending = append(d.pending, pending)
		return
	}
	d.deliverMemoryLocked(pending)
}

func (d *Directory) deliverMemoryLocked(n pendingNotice) {
	watch := d.watches[n.ChannelID]
	if watch == nil || watch.generation != n.Generation || !watch.active.Load() {
		return
	}
	select {
	case watch.queue <- notice{state: n.State, number: n.Number, body: n.Body}:
	default:
		// The bounded in-memory queue cannot backpressure an API mutation.
		// Queue saturation is a documented emulator limit.
	}
}

type deliveryOutcome int

const (
	deliveryComplete deliveryOutcome = iota
	deliveryRetry
)

func (d *Directory) sendNotice(ctx context.Context, channel object, expires time.Time, item notice) deliveryOutcome {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var payload []byte
	if item.body != nil {
		var err error
		payload, err = json.Marshal(item.body)
		if err != nil {
			return deliveryComplete
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, str(channel, "address"), bytes.NewReader(payload))
	if err != nil || !callback.AllowedWebhook(req.URL) {
		return deliveryComplete
	}
	req.Header.Set("User-Agent", "APIs-Google")
	if len(payload) > 0 {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	req.Header.Set("X-Goog-Channel-ID", str(channel, "id"))
	req.Header.Set("X-Goog-Resource-ID", str(channel, "resourceId"))
	req.Header.Set("X-Goog-Resource-URI", str(channel, "resourceUri"))
	req.Header.Set("X-Goog-Resource-State", item.state)
	req.Header.Set("X-Goog-Message-Number", strconv.FormatUint(item.number, 10))
	req.Header.Set("X-Goog-Channel-Expiration", expires.UTC().Format(http.TimeFormat))
	if token := str(channel, "token"); token != "" {
		req.Header.Set("X-Goog-Channel-Token", token)
	}
	resp, err := d.deliveryClient.Do(req)
	if err != nil {
		return deliveryRetry
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
	resp.Body.Close()
	switch resp.StatusCode {
	case 500, 502, 503, 504:
		return deliveryRetry
	default:
		if resp.StatusCode != 200 && resp.StatusCode != 201 && resp.StatusCode != 202 && resp.StatusCode != 204 && resp.StatusCode != 102 {
			slog.Warn("webhook permanently rejected", "channel_id", str(channel, "id"), "status", resp.StatusCode)
		}
		return deliveryComplete
	}
}

func (d *Directory) runWatch(ctx context.Context, watch *watchRegistration) {
	for item := range watch.queue {
		for attempt := 0; attempt < 3 && watch.active.Load(); attempt++ {
			if !watch.expires.After(time.Now()) {
				break
			}
			if d.sendNotice(ctx, watch.channel, watch.expires, item) == deliveryComplete {
				break
			}
			if attempt < 2 {
				timer := time.NewTimer(time.Duration(1<<attempt) * 100 * time.Millisecond)
				select {
				case <-timer.C:
				case <-ctx.Done():
					timer.Stop()
					return
				}
			}
		}
	}
}

func (d *Directory) registerWatchLocked(r *http.Request, kind, application, userKey, userID string) (any, int, error) {
	if d.watchesClosed {
		return nil, 0, &apiError{status: http.StatusServiceUnavailable, text: "watch service is closed"}
	}
	q := r.URL.Query()
	if kind == "reports" && userKey != "all" {
		return nil, 0, &apiError{status: 501, reason: "notImplemented", text: "actor filtering is not modeled"}
	}
	if kind == "reports" {
		if err := unsupportedReportsFilter(q, true); err != nil {
			return nil, 0, err
		}
	}
	filterParameter, filterResourceID, err := resourceFilter(q.Get("filters"))
	if err != nil {
		return nil, 0, err
	}
	if kind == "users" {
		for _, key := range []string{"query", "maxResults", "orderBy", "pageToken", "sortOrder", "showDeleted", "viewType"} {
			if q.Get(key) != "" {
				return nil, 0, unsupported("Directory watch " + key + " filtering is not implemented")
			}
		}
		if d.configured != "" && (q.Get("domain") != "" && q.Get("domain") != d.configured || q.Get("customer") != "" && q.Get("customer") != "my_customer" && q.Get("customer") != customer(d.configured)) {
			return nil, 0, bad("watch is outside configured organization")
		}
	}
	if kind != "reports" && (q.Get("groupIdFilter") != "" || q.Get("filters") != "") {
		return nil, 0, unsupported("Directory watch filter is not implemented")
	}
	customerID := q.Get("customerId")
	if kind == "users" {
		customerID = q.Get("customer")
		if customerID == "my_customer" {
			customerID = customer(d.primary)
		}
	}
	body, err := decode(r)
	if err != nil {
		return nil, 0, err
	}
	id, address := str(body, "id"), str(body, "address")
	target, err := url.Parse(address)
	token, tokenIsString := body["token"].(string)
	_, tokenSet := body["token"]
	if id == "" || len(id) > 64 || !channelHeaderValue(id) || tokenSet && !tokenIsString ||
		len(token) > 256 || !channelHeaderValue(token) || err != nil || !callback.AllowedWebhook(target) || str(body, "type") != "web_hook" {
		return nil, 0, bad("invalid channel")
	}
	if existing := d.watches[id]; existing != nil && !existing.expires.After(time.Now()) {
		d.stopWatchLocked(existing)
	}
	if d.watches[id] != nil {
		return nil, 0, conflict("channel already exists")
	}
	expiry := time.Now().Add(2 * time.Hour)
	if raw := str(body, "expiration"); raw != "" {
		ms, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || ms <= time.Now().UnixMilli() {
			return nil, 0, bad("invalid channel expiration")
		}
		expiry = time.UnixMilli(ms)
		if !expiry.Equal(time.Unix(0, expiry.UnixNano())) {
			return nil, 0, bad("invalid channel expiration")
		}
	}
	if params, ok := body["params"].(map[string]any); ok {
		if ttl, ok := params["ttl"].(string); ok && str(body, "expiration") == "" {
			seconds, err := strconv.Atoi(ttl)
			if err != nil || seconds < 1 || seconds > 172800 {
				return nil, 0, bad("invalid channel ttl")
			}
			expiry = time.Now().Add(time.Duration(seconds) * time.Second)
		}
	}
	resourceKey := kind + ":" + application + ":" + userKey + ":" + userID
	digest := sha256.Sum256([]byte(resourceKey))
	resourceURL := *r.URL
	resourceURL.Path = strings.TrimSuffix(resourceURL.Path, "/watch")
	resourceURL.Host = r.Host
	resourceURL.Scheme = "http"
	if r.TLS != nil {
		resourceURL.Scheme = "https"
	}
	channel := object{
		"kind": "api#channel", "id": id, "type": "web_hook", "address": address,
		"resourceId":  hex.EncodeToString(digest[:16]),
		"resourceUri": resourceURL.String(), "expiration": strconv.FormatInt(expiry.UnixMilli(), 10),
	}
	if raw, ok := body["payload"]; ok {
		payload, valid := raw.(bool)
		if !valid {
			return nil, 0, bad("invalid channel payload flag")
		}
		channel["payload"] = payload
	}
	if token != "" {
		channel["token"] = token
	}
	watch := &watchRegistration{
		channel: channel, kind: kind, application: application, userKey: userKey,
		userID: userID, eventName: q.Get("eventName"), event: q.Get("event"), customerID: customerID,
		domain: q.Get("domain"), resourceID: str(channel, "resourceId"),
		filterResourceID: filterResourceID,
		filterParameter:  filterParameter,
		queue:            make(chan notice, 256), expires: expiry,
		generation: d.id(),
	}
	watch.active.Store(true)
	d.watches[id] = watch
	if d.db == nil {
		d.startMemoryWatchLocked(watch)
	}
	d.queueNoticeLocked(watch, "sync")
	return clone(channel), 200, nil
}

func (d *Directory) startMemoryWatchLocked(watch *watchRegistration) {
	if watch.queue == nil {
		watch.queue = make(chan notice, 256)
	}
	ctx, cancel := context.WithCancel(context.Background())
	watch.cancel = cancel
	d.watchWorkers.Go(func() { d.runWatch(ctx, watch) })
	watch.timer = time.AfterFunc(time.Until(watch.expires), func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.watches[str(watch.channel, "id")] == watch {
			d.stopWatchLocked(watch)
		}
	})
}

func (d *Directory) stopWatchLocked(watch *watchRegistration) {
	watch.active.Store(false)
	if watch.timer != nil {
		watch.timer.Stop()
	}
	if watch.cancel != nil {
		watch.cancel()
	}
	delete(d.watches, str(watch.channel, "id"))
	if watch.queue != nil {
		close(watch.queue)
	}
}

func channelHeaderValue(value string) bool {
	return value == strings.Trim(value, " \t") &&
		!strings.ContainsFunc(value, func(r rune) bool { return r < ' ' && r != '\t' || r == 127 })
}

func (d *Directory) stopChannel(r *http.Request, service string) (any, int, error) {
	body, err := decode(r)
	if err != nil {
		return nil, 0, err
	}
	watch := d.watches[str(body, "id")]
	if watch == nil || str(body, "resourceId") != str(watch.channel, "resourceId") || service == "directory" && watch.kind == "reports" || service == "reports" && watch.kind != "reports" {
		return nil, 0, missing("channel not found")
	}
	d.stopWatchLocked(watch)
	return nil, 204, nil
}

func (d *Directory) ServeReportsHTTP(w http.ResponseWriter, r *http.Request) {
	d.respondLocked(w, r, d.serveReportsLocked)
}

func (d *Directory) serveReportsLocked(w http.ResponseWriter, r *http.Request) {
	if err := responseFormat(r, "media", "proto"); err != nil {
		writeError(w, err)
		return
	}
	path := strings.Trim(r.URL.Path, "/")
	if path == "admin/reports_v1/channels/stop" && r.Method == http.MethodPost {
		_, status, err := d.stopChannel(r, "reports")
		if err != nil {
			writeError(w, err)
		} else {
			w.WriteHeader(status)
		}
		return
	}
	const prefix = "admin/reports/v1/activity/users/"
	if !strings.HasPrefix(path, prefix) {
		writeError(w, missing("route not found"))
		return
	}
	parts := strings.Split(strings.TrimPrefix(path, prefix), "/")
	if len(parts) < 3 || parts[1] != "applications" || parts[2] != "admin" {
		writeError(w, &apiError{status: 501, reason: "notImplemented", text: "only admin activities are modeled"})
		return
	}
	var result any
	var status int
	var err error
	if len(parts) == 3 && r.Method == http.MethodGet {
		result, status, err = d.listActivitiesLocked(r, parts[0])
	} else if len(parts) == 4 && parts[3] == "watch" && r.Method == http.MethodPost {
		result, status, err = d.registerWatchLocked(r, "reports", "admin", parts[0], "")
	} else {
		err = missing("route not found")
	}
	if err != nil {
		writeError(w, err)
	} else {
		writeJSON(w, status, result)
	}
}

func (d *Directory) ServeDirectoryChannelsStopHTTP(w http.ResponseWriter, r *http.Request) {
	d.respondLocked(w, r, d.serveDirectoryChannelsStopLocked)
}

func (d *Directory) serveDirectoryChannelsStopLocked(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, missing("route not found"))
		return
	}
	if err := responseFormat(r, "media", "proto"); err != nil {
		writeError(w, err)
		return
	}
	_, status, err := d.stopChannel(r, "directory")
	if err != nil {
		writeError(w, err)
	} else {
		w.WriteHeader(status)
	}
}

func (d *Directory) listActivitiesLocked(r *http.Request, userKey string) (any, int, error) {
	q := r.URL.Query()
	if userKey != "all" {
		return nil, 0, &apiError{status: 501, reason: "notImplemented", text: "actor filtering is not modeled"}
	}
	filterParameter, filterResourceID, err := resourceFilter(q.Get("filters"))
	if err != nil {
		return nil, 0, err
	}
	if err := unsupportedReportsFilter(q, false); err != nil {
		return nil, 0, err
	}
	var start, end time.Time
	for _, item := range []struct {
		value  string
		target *time.Time
	}{{q.Get("startTime"), &start}, {q.Get("endTime"), &end}} {
		if item.value == "" {
			continue
		}
		parsed, err := time.Parse(time.RFC3339Nano, item.value)
		if err != nil {
			return nil, 0, bad("invalid activity time")
		}
		*item.target = parsed
	}
	if !start.IsZero() && (start.After(time.Now()) || !end.IsZero() && !start.Before(end)) {
		return nil, 0, bad("startTime must precede endTime and the current time")
	}
	limit := 1000
	if raw := q.Get("maxResults"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 1000 {
			return nil, 0, bad("invalid maxResults")
		}
		limit = parsed
	}
	// The token names the last returned activity by sequence and a hash of
	// its content. A reset or import can reuse a sequence, so both must match
	// an activity in the current log. Tokens from earlier formats are rejected
	// and clients restart pagination.
	next := len(d.activities) - 1
	if token := q.Get("pageToken"); token != "" {
		decoded, err := base64.RawURLEncoding.DecodeString(token)
		if err != nil {
			return nil, 0, bad("invalid pageToken")
		}
		raw, ok := strings.CutPrefix(string(decoded), "v2:")
		sequence, fingerprint, hasFingerprint := strings.Cut(raw, ":")
		if !ok || !hasFingerprint {
			return nil, 0, bad("invalid pageToken")
		}
		cursor, err := strconv.ParseUint(sequence, 10, 64)
		if err != nil || cursor == 0 {
			return nil, 0, bad("invalid pageToken")
		}
		index, found := slices.BinarySearchFunc(d.activities, cursor, func(a auditRecord, target uint64) int {
			return cmp.Compare(a.sequence, target)
		})
		if !found || activityFingerprint(d.activities[index]) != fingerprint {
			return nil, 0, bad("invalid pageToken")
		}
		next = index - 1
	}
	items := make([]object, 0, min(limit, len(d.activities)))
	hasMore := false
	var last *auditRecord
	customerID, event := q.Get("customerId"), q.Get("eventName")
	for i := next; i >= 0; i-- {
		activity := d.activities[i]
		if customerID != "" && customerID != "my_customer" && customerID != customer(activity.domain) {
			continue
		}
		if event != "" && event != activity.name {
			continue
		}
		if filterParameter != "" && !matchesActivityParameter(activity.data, filterParameter, filterResourceID) {
			continue
		}
		if !start.IsZero() && activity.at.Before(start) || !end.IsZero() && activity.at.After(end) {
			continue
		}
		if len(items) == limit {
			hasMore = true
			break
		}
		items = append(items, clone(activity.data))
		last = &d.activities[i]
	}
	result := object{"kind": "reports#activities", "items": items}
	if hasMore {
		result["nextPageToken"] = base64.RawURLEncoding.EncodeToString([]byte("v2:" + strconv.FormatUint(last.sequence, 10) + ":" + activityFingerprint(*last)))
	}
	return result, 200, nil
}

// activityFingerprint identifies an activity's content, so a replacement
// that reuses a sequence and time is still distinguished.
func activityFingerprint(a auditRecord) string {
	raw, _ := json.Marshal(struct {
		Data object    `json:"data"`
		At   time.Time `json:"at"`
	}{a.data, a.at})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:8])
}

func unsupportedReportsFilter(q url.Values, watch bool) error {
	keys := []string{"groupIdFilter", "orgUnitID", "actorIpAddress", "applicationInfoFilter", "networkInfoFilter", "resourceDetailsFilter", "statusFilter", "agentInfoFilter", "deviceFilter"}
	if watch {
		keys = append(keys, "startTime", "endTime", "maxResults", "pageToken")
	}
	for _, key := range keys {
		// Any nonempty occurrence counts: q.Get reads only the first value.
		if slices.ContainsFunc(q[key], func(v string) bool { return v != "" }) {
			return &apiError{status: 501, reason: "notImplemented", text: key + " filtering is not modeled"}
		}
	}
	return nil
}

func resourceFilter(filter string) (string, string, error) {
	if filter == "" {
		return "", "", nil
	}
	key, value, ok := strings.Cut(filter, "==")
	key = strings.TrimSpace(key)
	if !ok || (key != "GROUP_EMAIL" && key != "NEW_VALUE") || strings.TrimSpace(value) == "" || strings.Contains(value, ",") {
		return "", "", unsupported("only single GROUP_EMAIL or NEW_VALUE equality filters are implemented")
	}
	return key, strings.Trim(strings.TrimSpace(value), "\""), nil
}

func reportObjects(raw any) []object {
	if objects, ok := raw.([]object); ok {
		return objects
	}
	var result []object
	if values, ok := raw.([]any); ok {
		for _, value := range values {
			if value, ok := value.(map[string]any); ok {
				result = append(result, value)
			}
		}
	}
	return result
}

func matchesActivityParameter(activity object, name, value string) bool {
	for _, event := range reportObjects(activity["events"]) {
		for _, parameter := range reportObjects(event["parameters"]) {
			if str(parameter, "name") == name && str(parameter, "value") == value {
				return true
			}
		}
	}
	return false
}
