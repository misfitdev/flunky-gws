package directory

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	calendarApplicationID = "435070579839"
	driveApplicationID    = "55656082996"
)

type transferSelection struct {
	applicationID string
	drivePrivate  bool
	driveShared   bool
	release       bool
	params        []object
}

func transferApplication(id string) object {
	switch id {
	case calendarApplicationID:
		return object{
			"kind": "admin#datatransfer#ApplicationResource", "id": id,
			"name":           "Google Calendar",
			"transferParams": []object{{"key": "RELEASE_RESOURCES", "value": []string{"TRUE"}}},
		}
	case driveApplicationID:
		return object{
			"kind": "admin#datatransfer#ApplicationResource", "id": id,
			"name":           "Google Docs and Google Drive",
			"transferParams": []object{{"key": "PRIVACY_LEVEL", "value": []string{"PRIVATE", "SHARED"}}},
		}
	}
	return nil
}

func (d *Directory) ServeDataTransferHTTP(w http.ResponseWriter, r *http.Request) {
	d.respondLocked(w, r, d.serveDataTransferLocked)
}

func (d *Directory) serveDataTransferLocked(w http.ResponseWriter, r *http.Request) {
	if err := responseFormat(r, "media", "proto"); err != nil {
		writeError(w, err)
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/admin/datatransfer/v1/")
	parts := strings.Split(path, "/")
	var result any
	var status int
	var err error
	switch {
	case len(parts) == 1 && parts[0] == "applications" && r.Method == http.MethodGet:
		result, status, err = d.listTransferApplications(r)
	case len(parts) == 2 && parts[0] == "applications" && r.Method == http.MethodGet:
		application := transferApplication(parts[1])
		if application == nil {
			err = missing("application not found")
		} else {
			result, status = application, http.StatusOK
		}
	case len(parts) == 1 && parts[0] == "transfers" && r.Method == http.MethodPost:
		result, status, err = d.insertTransfer(r)
	case len(parts) == 1 && parts[0] == "transfers" && r.Method == http.MethodGet:
		result, status, err = d.listTransfers(r)
	case len(parts) == 2 && parts[0] == "transfers" && r.Method == http.MethodGet:
		if transfer := d.transfers[parts[1]]; transfer != nil {
			result, status = clone(transfer), 200
		} else {
			err = missing("transfer not found")
		}
	default:
		err = missing("route not found")
	}
	if err != nil {
		writeError(w, err)
	} else {
		writeJSON(w, status, result)
	}
}

func (d *Directory) listTransferApplications(r *http.Request) (any, int, error) {
	if !d.matchesTransferCustomer(r) {
		return object{"kind": "admin#datatransfer#applicationsList", "applications": []object{}}, 200, nil
	}
	items := []object{transferApplication(calendarApplicationID), transferApplication(driveApplicationID)}
	pageItems, next, err := page(items, r.URL.Query(), 100)
	if err != nil {
		return nil, 0, err
	}
	result := object{"kind": "admin#datatransfer#applicationsList", "applications": pageItems}
	if next != "" {
		result["nextPageToken"] = next
	}
	return result, 200, nil
}

func (d *Directory) matchesTransferCustomer(r *http.Request) bool {
	id := r.URL.Query().Get("customerId")
	return id == "" || id == "my_customer" || d.primary != "" && id == customer(d.primary)
}

func (d *Directory) insertTransfer(r *http.Request) (any, int, error) {
	body, err := decode(r)
	if err != nil {
		return nil, 0, err
	}
	oldID, newID := str(body, "oldOwnerUserId"), str(body, "newOwnerUserId")
	oldOwner, newOwner := d.users[oldID], d.users[newID]
	if oldID == "" || newID == "" || oldID == newID || oldOwner == nil || newOwner == nil || oldOwner.deleted || newOwner.deleted || oldOwner.customer != newOwner.customer {
		return nil, 0, bad("invalid transfer owners")
	}
	rawApplications, ok := body["applicationDataTransfers"].([]any)
	if !ok || len(rawApplications) == 0 {
		return nil, 0, bad("applicationDataTransfers is required")
	}
	selections := make([]transferSelection, 0, len(rawApplications))
	seen := map[string]bool{}
	for _, raw := range rawApplications {
		application, ok := raw.(map[string]any)
		if !ok {
			return nil, 0, bad("invalid application transfer")
		}
		id := str(application, "applicationId")
		if transferApplication(id) == nil || seen[id] {
			return nil, 0, bad("unknown or duplicate applicationId")
		}
		seen[id] = true
		selection, err := parseTransferSelection(id, application)
		if err != nil {
			return nil, 0, err
		}
		selections = append(selections, selection)
	}
	applicationTransfers := make([]object, 0, len(selections))
	failed := false
	for _, selection := range selections {
		status := "COMPLETED"
		switch selection.applicationID {
		case driveApplicationID:
			if !d.transferDriveFixtures(oldID, newID, selection) {
				status, failed = "FAILED", true
			}
		case calendarApplicationID:
			if !d.transferCalendarFixtures(oldID, newID, selection) {
				status, failed = "FAILED", true
			}
		}
		applicationTransfers = append(applicationTransfers, object{
			"applicationId":             selection.applicationID,
			"applicationTransferParams": selection.params,
			"applicationTransferStatus": status,
		})
	}
	overallStatus := "COMPLETED"
	if failed {
		overallStatus = "FAILED"
	}
	id := d.id()
	transfer := object{
		"kind": "admin#datatransfer#DataTransfer", "id": id,
		"etag": etag(id, d.next), "oldOwnerUserId": oldID, "newOwnerUserId": newID,
		"requestTime":               time.Now().UTC().Format(time.RFC3339),
		"overallTransferStatusCode": overallStatus,
		"applicationDataTransfers":  applicationTransfers,
	}
	d.transfers[id] = transfer
	return clone(transfer), 200, nil
}

func (d *Directory) transferDriveFixtures(oldID, newID string, selection transferSelection) bool {
	selected := make([]object, 0)
	for _, file := range d.driveFiles {
		if str(file, "ownerUserId") != oldID || !(selection.drivePrivate && file["shared"] == false || selection.driveShared && file["shared"] == true) {
			continue
		}
		if file["failTransfer"] == true {
			return false
		}
		selected = append(selected, file)
	}
	for _, file := range selected {
		file["ownerUserId"] = newID
	}
	return true
}

func (d *Directory) transferCalendarFixtures(oldID, newID string, selection transferSelection) bool {
	selected := make([]object, 0)
	now := time.Now()
	for _, event := range d.calendarEvents {
		start, _ := time.Parse(time.RFC3339, str(event, "startTime"))
		if str(event, "ownerUserId") != oldID || !start.After(now) || event["private"] != false || event["primaryCalendar"] != true || event["hasGuestOrResource"] != true {
			continue
		}
		if event["failTransfer"] == true {
			return false
		}
		selected = append(selected, event)
	}
	for _, event := range selected {
		event["ownerUserId"] = newID
		if selection.release && event["hasResource"] == true {
			event["resourceReleased"] = true
		}
	}
	return true
}

func parseTransferSelection(id string, application object) (transferSelection, error) {
	result := transferSelection{applicationID: id, driveShared: id == driveApplicationID, params: []object{}}
	rawParams, exists := application["applicationTransferParams"]
	if !exists {
		return result, nil
	}
	params, ok := rawParams.([]any)
	if !ok {
		return result, bad("invalid applicationTransferParams")
	}
	seen := map[string]bool{}
	for _, raw := range params {
		param, ok := raw.(map[string]any)
		if !ok {
			return result, bad("invalid application transfer parameter")
		}
		key := str(param, "key")
		if seen[key] {
			return result, bad("duplicate application transfer parameter")
		}
		seen[key] = true
		rawValues, ok := param["value"].([]any)
		if !ok || len(rawValues) == 0 {
			return result, bad("application transfer parameter values are required")
		}
		values := make([]string, 0, len(rawValues))
		for _, rawValue := range rawValues {
			value, ok := rawValue.(string)
			if !ok || slices.Contains(values, value) {
				return result, bad("invalid application transfer parameter value")
			}
			values = append(values, value)
		}
		switch {
		case id == driveApplicationID && key == "PRIVACY_LEVEL":
			result.drivePrivate, result.driveShared = false, false
			for _, value := range values {
				switch value {
				case "PRIVATE":
					result.drivePrivate = true
				case "SHARED":
					result.driveShared = true
				default:
					return result, bad("invalid PRIVACY_LEVEL")
				}
			}
		case id == calendarApplicationID && key == "RELEASE_RESOURCES" && len(values) == 1 && values[0] == "TRUE":
			result.release = true
		default:
			return result, bad("unsupported application transfer parameter")
		}
		result.params = append(result.params, object{"key": key, "value": values})
	}
	return result, nil
}

func (d *Directory) listTransfers(r *http.Request) (any, int, error) {
	items := make([]object, 0, len(d.transfers))
	if d.matchesTransferCustomer(r) {
		for _, transfer := range d.transfers {
			if oldID := r.URL.Query().Get("oldOwnerUserId"); oldID != "" && oldID != str(transfer, "oldOwnerUserId") {
				continue
			}
			if newID := r.URL.Query().Get("newOwnerUserId"); newID != "" && newID != str(transfer, "newOwnerUserId") {
				continue
			}
			if status := r.URL.Query().Get("status"); status != "" && status != str(transfer, "overallTransferStatusCode") {
				continue
			}
			items = append(items, clone(transfer))
		}
	}
	slices.SortFunc(items, func(a, b object) int {
		left, _ := strconv.ParseUint(str(a, "id"), 10, 64)
		right, _ := strconv.ParseUint(str(b, "id"), 10, 64)
		if left < right {
			return 1
		}
		if left > right {
			return -1
		}
		return 0
	})
	pageItems, next, err := page(items, r.URL.Query(), 100)
	if err != nil {
		return nil, 0, err
	}
	result := object{"kind": "admin#datatransfer#dataTransfersList", "dataTransfers": pageItems}
	if next != "" {
		result["nextPageToken"] = next
	}
	return result, 200, nil
}
