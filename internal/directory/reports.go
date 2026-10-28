package directory

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

type auditRecord struct {
	data                             object
	name, domain, resourceID, userID string
	at                               time.Time
}

type notice struct {
	state  string
	number uint64
}

type watchRegistration struct {
	channel                                                          object
	kind, application, userKey, eventName, event, domain, customerID string
	resourceID, userID, groupIDFilter, filterResourceID              string
	queue                                                            chan notice
	timer                                                            *time.Timer
	active                                                           atomic.Bool
	sequence                                                         uint64
	expires                                                          time.Time
}

// recordActivityLocked is called only after a mutation commits while d.mu is
// held. Rejected writes never reach this method. Delivery runs after the lock.
func (d *Directory) recordActivityLocked(name, category, domain, resourceID, userID, userEvent, aliasEvent string) {
	at := time.Now().UTC()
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
		activity := object{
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
		d.activities = append(d.activities, auditRecord{data: activity, name: name, domain: domain, resourceID: resourceID, userID: userID, at: at})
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
			if watch.groupIDFilter != "" && watch.groupIDFilter != resourceID || watch.filterResourceID != "" && watch.filterResourceID != resourceID {
				continue
			}
		case "users":
			if userEvent == "" || watch.event != "" && watch.event != userEvent || watch.domain != "" && watch.domain != domain {
				continue
			}
		case "aliases":
			if aliasEvent == "" || watch.userID != userID || watch.event != "" && watch.event != aliasEvent {
				continue
			}
		default:
			continue
		}
		d.queueNoticeLocked(watch, "exists")
	}
}

func (d *Directory) queueNoticeLocked(watch *watchRegistration, state string) {
	watch.sequence++
	select {
	case watch.queue <- notice{state: state, number: watch.sequence}:
	default:
		// The bounded in-memory queue cannot backpressure an API mutation.
		// Queue saturation is a documented emulator limit.
	}
}

func (d *Directory) runWatch(watch *watchRegistration) {
	for item := range watch.queue {
		if !watch.active.Load() {
			continue
		}
		for attempt := 0; attempt < 3 && watch.active.Load(); attempt++ {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, str(watch.channel, "address"), nil)
			if err != nil {
				cancel()
				break
			}
			req.Header.Set("X-Goog-Channel-ID", str(watch.channel, "id"))
			req.Header.Set("X-Goog-Resource-ID", str(watch.channel, "resourceId"))
			req.Header.Set("X-Goog-Resource-URI", str(watch.channel, "resourceUri"))
			req.Header.Set("X-Goog-Resource-State", item.state)
			req.Header.Set("X-Goog-Message-Number", strconv.FormatUint(item.number, 10))
			if token := str(watch.channel, "token"); token != "" {
				req.Header.Set("X-Goog-Channel-Token", token)
			}
			resp, err := d.deliveryClient.Do(req)
			if err == nil {
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
				resp.Body.Close()
			}
			cancel()
			if err == nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
				break
			}
			if attempt < 2 {
				time.Sleep(time.Duration(1<<attempt) * 100 * time.Millisecond)
			}
		}
	}
}

func (d *Directory) registerWatchLocked(r *http.Request, kind, application, userKey, userID string) (any, int, error) {
	q := r.URL.Query()
	if kind == "reports" && userKey != "all" {
		return nil, 0, &apiError{status: 501, reason: "notImplemented", text: "actor filtering is not modeled"}
	}
	if kind == "reports" {
		if err := unsupportedReportsFilter(q, true); err != nil {
			return nil, 0, err
		}
	}
	filterResourceID, err := resourceFilter(q.Get("filters"))
	if err != nil {
		return nil, 0, err
	}
	body, err := decode(r)
	if err != nil {
		return nil, 0, err
	}
	id, address := str(body, "id"), str(body, "address")
	target, err := url.Parse(address)
	if id == "" || err != nil || !allowedCallback(target) || str(body, "type") != "web_hook" {
		return nil, 0, bad("invalid channel")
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
	channel := object{
		"kind": "api#channel", "id": id, "type": "web_hook", "address": address,
		"resourceId":  hex.EncodeToString(digest[:16]),
		"resourceUri": r.URL.String(), "expiration": strconv.FormatInt(expiry.UnixMilli(), 10),
	}
	if token := str(body, "token"); token != "" {
		channel["token"] = token
	}
	watch := &watchRegistration{
		channel: channel, kind: kind, application: application, userKey: userKey,
		userID: userID, eventName: q.Get("eventName"), event: q.Get("event"), customerID: q.Get("customerId"),
		domain: q.Get("domain"), resourceID: str(channel, "resourceId"),
		groupIDFilter: q.Get("groupIdFilter"), filterResourceID: filterResourceID,
		queue: make(chan notice, 256), expires: expiry,
	}
	watch.active.Store(true)
	d.watches[id] = watch
	go d.runWatch(watch)
	d.queueNoticeLocked(watch, "sync")
	watch.timer = time.AfterFunc(time.Until(expiry), func() {
		d.mu.Lock()
		if d.watches[id] == watch {
			d.stopWatchLocked(watch)
		}
		d.mu.Unlock()
	})
	return clone(channel), 200, nil
}

func allowedCallback(target *url.URL) bool {
	if target == nil || target.Hostname() == "" || target.User != nil || target.Fragment != "" {
		return false
	}
	if target.Scheme == "https" {
		return true
	}
	if target.Scheme != "http" {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(target.Hostname(), "."))
	if host == "localhost" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return true
	}
	for _, allowed := range strings.Split(os.Getenv("FLOCI_GWS_HTTP_CALLBACK_HOSTS"), ",") {
		if host == strings.ToLower(strings.TrimSpace(allowed)) {
			return true
		}
	}
	return false
}

func (d *Directory) stopWatchLocked(watch *watchRegistration) {
	watch.active.Store(false)
	if watch.timer != nil {
		watch.timer.Stop()
	}
	delete(d.watches, str(watch.channel, "id"))
	close(watch.queue)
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
	d.mu.Lock()
	defer d.mu.Unlock()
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
	if r.Method != http.MethodPost {
		writeError(w, missing("route not found"))
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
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
	filterResourceID, err := resourceFilter(q.Get("filters"))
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
	limit := 1000
	if raw := q.Get("maxResults"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 1000 {
			return nil, 0, bad("invalid maxResults")
		}
		limit = parsed
	}
	startIndex := 0
	if token := q.Get("pageToken"); token != "" {
		decoded, err := base64.RawURLEncoding.DecodeString(token)
		if err != nil {
			return nil, 0, bad("invalid pageToken")
		}
		startIndex, err = strconv.Atoi(string(decoded))
		if err != nil || startIndex < 0 {
			return nil, 0, bad("invalid pageToken")
		}
	}
	items := make([]object, 0)
	for i := len(d.activities) - 1; i >= 0; i-- {
		activity := d.activities[i]
		if customerID := q.Get("customerId"); customerID != "" && customerID != "my_customer" && customerID != customer(activity.domain) {
			continue
		}
		if event := q.Get("eventName"); event != "" && event != activity.name {
			continue
		}
		if groupID := q.Get("groupIdFilter"); groupID != "" && groupID != activity.resourceID || filterResourceID != "" && filterResourceID != activity.resourceID {
			continue
		}
		if !start.IsZero() && activity.at.Before(start) || !end.IsZero() && activity.at.After(end) {
			continue
		}
		items = append(items, clone(activity.data))
	}
	if startIndex > len(items) {
		return nil, 0, bad("invalid pageToken")
	}
	endIndex := min(startIndex+limit, len(items))
	result := object{"kind": "reports#activities", "items": items[startIndex:endIndex]}
	if endIndex < len(items) {
		result["nextPageToken"] = base64.RawURLEncoding.EncodeToString([]byte(strconv.Itoa(endIndex)))
	}
	return result, 200, nil
}

func unsupportedReportsFilter(q url.Values, watch bool) error {
	keys := []string{"orgUnitID", "actorIpAddress", "applicationInfoFilter", "networkInfoFilter", "resourceDetailsFilter", "statusFilter"}
	if watch {
		keys = append(keys, "startTime", "endTime", "maxResults", "pageToken")
	}
	for _, key := range keys {
		if q.Get(key) != "" {
			return &apiError{status: 501, reason: "notImplemented", text: key + " filtering is not modeled"}
		}
	}
	return nil
}

func resourceFilter(filter string) (string, error) {
	if filter == "" {
		return "", nil
	}
	key, value, ok := strings.Cut(filter, "==")
	if !ok || strings.TrimSpace(key) != "RESOURCE_ID" || strings.TrimSpace(value) == "" {
		return "", &apiError{status: 501, reason: "notImplemented", text: "only RESOURCE_ID report filters are modeled"}
	}
	return strings.Trim(strings.TrimSpace(value), "\""), nil
}
