package directory

import (
	"net/http"
	"slices"
	"strings"
	"time"
)

// ServeFixturesHTTP exposes the seed, ownership readback and cleanup required by
// the Data Transfer workflow. These routes are emulator-specific, not Drive or
// Calendar API emulation.
func (d *Directory) ServeFixturesHTTP(w http.ResponseWriter, r *http.Request) {
	d.respondLocked(w, r, d.serveFixturesLocked)
}

func (d *Directory) serveFixturesLocked(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/_floci/fixtures/")
	parts := strings.Split(path, "/")
	var kind string
	var items map[string]object
	if len(parts) >= 2 && parts[0] == "drive" && parts[1] == "files" {
		kind, items = "drive", d.driveFiles
	} else if len(parts) >= 2 && parts[0] == "calendar" && parts[1] == "events" {
		kind, items = "calendar", d.calendarEvents
	} else {
		writeError(w, missing("fixture route not found"))
		return
	}
	var result any
	var status int
	var err error
	switch {
	case len(parts) == 2 && r.Method == http.MethodPost:
		result, status, err = d.insertOwnershipFixture(r, kind, items)
	case len(parts) == 2 && r.Method == http.MethodGet:
		result, status, err = listOwnershipFixtures(r, items)
	case len(parts) == 3 && r.Method == http.MethodGet:
		if item := items[parts[2]]; item != nil {
			result, status = clone(item), 200
		} else {
			err = missing("fixture not found")
		}
	case len(parts) == 3 && r.Method == http.MethodDelete:
		if items[parts[2]] != nil {
			delete(items, parts[2])
			w.WriteHeader(http.StatusNoContent)
			return
		}
		err = missing("fixture not found")
	default:
		err = missing("fixture route not found")
	}
	if err != nil {
		writeError(w, err)
	} else {
		writeJSON(w, status, result)
	}
}

func (d *Directory) insertOwnershipFixture(r *http.Request, kind string, items map[string]object) (any, int, error) {
	body, err := decode(r)
	if err != nil {
		return nil, 0, err
	}
	ownerID := str(body, "ownerUserId")
	if owner := d.users[ownerID]; owner == nil || owner.deleted {
		return nil, 0, bad("ownerUserId must identify an active user")
	}
	var data object
	switch kind {
	case "drive":
		shared, ok := body["shared"].(bool)
		if !ok {
			return nil, 0, bad("shared must be a boolean")
		}
		data = object{"ownerUserId": ownerID, "shared": shared}
	case "calendar":
		startTime := str(body, "startTime")
		if _, err := time.Parse(time.RFC3339, startTime); err != nil {
			return nil, 0, bad("startTime must be RFC3339")
		}
		data = object{"ownerUserId": ownerID, "startTime": startTime}
		for _, key := range []string{"private", "primaryCalendar", "hasGuestOrResource"} {
			value, ok := body[key].(bool)
			if !ok {
				return nil, 0, bad(key + " must be a boolean")
			}
			data[key] = value
		}
		if value, ok := body["hasResource"]; ok {
			hasResource, valid := value.(bool)
			if !valid || hasResource && data["hasGuestOrResource"] != true {
				return nil, 0, bad("invalid hasResource")
			}
			data["hasResource"] = hasResource
		} else {
			data["hasResource"] = false
		}
		data["resourceReleased"] = false
	}
	if raw, ok := body["failTransfer"]; ok {
		value, valid := raw.(bool)
		if !valid {
			return nil, 0, bad("failTransfer must be a boolean")
		}
		data["failTransfer"] = value
	} else {
		data["failTransfer"] = false
	}
	id := d.id()
	data["id"] = id
	items[id] = data
	return clone(data), 200, nil
}

func listOwnershipFixtures(r *http.Request, items map[string]object) (any, int, error) {
	result := make([]object, 0, len(items))
	for _, item := range items {
		if owner := r.URL.Query().Get("ownerUserId"); owner != "" && owner != str(item, "ownerUserId") {
			continue
		}
		result = append(result, clone(item))
	}
	slices.SortFunc(result, func(a, b object) int {
		return strings.Compare(str(a, "id"), str(b, "id"))
	})
	return object{"items": result}, 200, nil
}
