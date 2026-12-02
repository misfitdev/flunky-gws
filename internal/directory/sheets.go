package directory

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"

	"github.com/misfitdev/floci-gws/internal/responsefields"
)

type spreadsheetRecord struct {
	id          string
	title       string
	tabs        []*sheetTab
	nextTabID   int64
	nextChartID int64
}

type sheetTab struct {
	id          int64
	title       string
	grid        [][]any
	charts      []object
	rows        int
	cols        int
	objectSheet bool
}

func (s spreadsheetRecord) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		ID          string      `json:"id"`
		Title       string      `json:"title"`
		Tabs        []*sheetTab `json:"tabs"`
		NextTabID   int64       `json:"nextTabId"`
		NextChartID int64       `json:"nextChartId"`
	}{s.id, s.title, s.tabs, s.nextTabID, s.nextChartID})
}

func (s *spreadsheetRecord) UnmarshalJSON(raw []byte) error {
	var v struct {
		ID          string      `json:"id"`
		Title       string      `json:"title"`
		Tabs        []*sheetTab `json:"tabs"`
		NextTabID   int64       `json:"nextTabId"`
		NextChartID int64       `json:"nextChartId"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&v); err != nil {
		return err
	}
	s.id, s.title, s.tabs, s.nextTabID, s.nextChartID = v.ID, v.Title, v.Tabs, v.NextTabID, v.NextChartID
	return nil
}

func (s sheetTab) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		ID          int64    `json:"id"`
		Title       string   `json:"title"`
		Grid        [][]any  `json:"grid"`
		Charts      []object `json:"charts"`
		Rows        int      `json:"rowCount,omitempty"`
		Cols        int      `json:"columnCount,omitempty"`
		ObjectSheet bool     `json:"objectSheet,omitempty"`
	}{s.id, s.title, s.grid, s.charts, s.rows, s.cols, s.objectSheet})
}

func (s *sheetTab) UnmarshalJSON(raw []byte) error {
	var v struct {
		ID          int64    `json:"id"`
		Title       string   `json:"title"`
		Grid        [][]any  `json:"grid"`
		Charts      []object `json:"charts"`
		Rows        *int     `json:"rowCount,omitempty"`
		Cols        *int     `json:"columnCount,omitempty"`
		ObjectSheet bool     `json:"objectSheet,omitempty"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&v); err != nil {
		return err
	}
	s.id, s.title, s.grid, s.charts = v.ID, v.Title, v.Grid, v.Charts
	s.rows, s.cols, s.objectSheet = 0, 0, v.ObjectSheet
	if v.Rows != nil {
		s.rows = *v.Rows
	}
	if v.Cols != nil {
		s.cols = *v.Cols
	}
	if !s.objectSheet && v.Rows == nil && v.Cols == nil && len(s.charts) > 0 && len(s.grid) == 0 {
		s.objectSheet = true
	}
	if !s.objectSheet {
		if v.Rows == nil {
			s.rows = max(1000, len(s.grid))
		}
		if v.Cols == nil {
			s.cols = 26
			for _, row := range s.grid {
				s.cols = max(s.cols, len(row))
			}
		}
	}
	return nil
}

// ServeSheetsHTTP implements the Sheets v4 methods used by a chart workflow.
func (d *Directory) ServeSheetsHTTP(w http.ResponseWriter, r *http.Request) {
	d.respondLocked(w, r, d.serveSheetsLocked)
}

func (d *Directory) serveSheetsLocked(w http.ResponseWriter, r *http.Request) {
	if err := validateSheetsQuery(r); err != nil {
		writeServiceError(w, err)
		return
	}
	var result any
	var status int
	var err error
	path := strings.TrimPrefix(r.URL.Path, "/v4/spreadsheets")
	switch {
	case path == "" && r.Method == http.MethodPost:
		result, status, err = d.createSpreadsheet(r)
	case strings.HasPrefix(path, "/"):
		rest := strings.TrimPrefix(path, "/")
		if id, ok := strings.CutSuffix(rest, ":batchUpdate"); ok && r.Method == http.MethodPost {
			result, status, err = d.batchUpdateSpreadsheet(r, id)
		} else if id, rangePath, ok := strings.Cut(rest, "/values/"); ok {
			result, status, err = d.sheetValuesRoute(r, id, rangePath)
		} else if r.Method == http.MethodGet && !strings.Contains(rest, "/") {
			if sheet := d.spreadsheets[rest]; sheet != nil {
				if len(r.URL.Query()["ranges"]) > 0 {
					err = unsupported("spreadsheet get range filtering is not implemented")
				} else if r.URL.Query().Get("includeGridData") == "true" && responsefields.Selects(r, "sheets", "data") {
					result, err = sheet.responseWithGrid()
					status = http.StatusOK
				} else {
					result, status = sheet.response(), http.StatusOK
				}
			} else {
				err = missing("spreadsheet not found")
			}
		} else {
			err = missing("route not found")
		}
	default:
		err = missing("route not found")
	}
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeJSON(w, status, result)
}

func (d *Directory) createSpreadsheet(r *http.Request) (any, int, error) {
	body, err := decode(r)
	if err != nil {
		return nil, 0, err
	}
	if err := checkInputFields(body, "sheets:Spreadsheet", "properties", "sheets"); err != nil {
		return nil, 0, err
	}
	properties, _ := body["properties"].(map[string]any)
	if raw, ok := body["properties"]; ok && raw != nil && properties == nil {
		return nil, 0, bad("invalid spreadsheet properties")
	}
	if err := checkInputFields(properties, "sheets:SpreadsheetProperties", "title"); err != nil {
		return nil, 0, err
	}
	if raw, ok := properties["title"]; ok && raw != nil {
		if _, valid := raw.(string); !valid {
			return nil, 0, bad("invalid spreadsheet title")
		}
	}
	title := str(properties, "title")
	if title == "" {
		title = "Untitled spreadsheet"
	}
	sheet := &spreadsheetRecord{title: title, nextChartID: 1}
	requested, _ := body["sheets"].([]any)
	if raw, ok := body["sheets"]; ok && raw != nil && requested == nil {
		return nil, 0, bad("sheets must be an array")
	}
	if len(requested) == 0 {
		requested = []any{object{"properties": object{"title": "Sheet1"}}}
	}
	var totalCells int64
	seen := make(map[string]bool)
	usedIDs := make(map[int64]bool)
	for _, raw := range requested {
		entry, ok := raw.(map[string]any)
		if !ok {
			return nil, 0, bad("invalid sheet")
		}
		if err := checkInputFields(entry, "sheets:Sheet", "properties"); err != nil {
			return nil, 0, err
		}
		props, _ := entry["properties"].(map[string]any)
		if raw, ok := entry["properties"]; ok && raw != nil && props == nil {
			return nil, 0, bad("invalid sheet properties")
		}
		if err := checkInputFields(props, "sheets:SheetProperties", "title", "sheetId", "gridProperties", "sheetType"); err != nil {
			return nil, 0, err
		}
		for _, field := range []string{"title", "sheetType"} {
			if raw, ok := props[field]; ok && raw != nil {
				if _, valid := raw.(string); !valid {
					return nil, 0, bad("invalid " + field)
				}
			}
		}
		name := str(props, "title")
		if name == "" {
			name = fmt.Sprintf("Sheet%d", len(sheet.tabs)+1)
		}
		if seen[strings.ToLower(name)] {
			return nil, 0, bad("duplicate sheet title")
		}
		seen[strings.ToLower(name)] = true
		tabID := int64(-1)
		if raw, ok := props["sheetId"]; ok {
			var valid bool
			tabID, valid = integer(raw)
			if !valid || tabID < 0 {
				return nil, 0, bad("invalid sheetId")
			}
			if usedIDs[tabID] {
				return nil, 0, bad("duplicate sheetId")
			}
			usedIDs[tabID] = true
		}
		if kind := str(props, "sheetType"); kind != "" && kind != "GRID" {
			return nil, 0, unsupported("creating non-grid sheets is not implemented")
		}
		rows, cols := int64(1000), int64(26)
		if raw, ok := props["gridProperties"]; ok {
			grid, valid := raw.(map[string]any)
			if !valid {
				return nil, 0, bad("invalid gridProperties")
			}
			if err := checkInputFields(grid, "sheets:GridProperties", "rowCount", "columnCount"); err != nil {
				return nil, 0, err
			}
			for key, raw := range grid {
				value, valid := integer(raw)
				if !valid {
					return nil, 0, bad("invalid grid dimension")
				}
				switch key {
				case "rowCount":
					rows = value
				case "columnCount":
					cols = value
				default:
					return nil, 0, unsupported("grid property is not implemented: " + key)
				}
			}
		}
		if rows < 1 || cols < 1 || cols > 18278 || rows > (10000000-totalCells)/cols {
			return nil, 0, bad("invalid spreadsheet grid dimensions")
		}
		totalCells += rows * cols
		if _, ok := entry["data"]; ok {
			return nil, 0, unsupported("spreadsheet create grid data is not implemented")
		}
		sheet.tabs = append(sheet.tabs, &sheetTab{id: tabID, title: name, rows: int(rows), cols: int(cols)})
	}
	for _, tab := range sheet.tabs {
		if tab.id < 0 {
			tab.id = availableID(sheet.nextTabID, func(id int64) bool { return usedIDs[id] })
			usedIDs[tab.id] = true
		}
		sheet.nextTabID = max(sheet.nextTabID, tab.id+1)
	}
	sheet.id = d.id()
	d.spreadsheets[sheet.id] = sheet
	return sheet.response(), http.StatusOK, nil
}

func (s *spreadsheetRecord) availableTabID() int64 {
	return availableID(s.nextTabID, func(id int64) bool {
		for _, tab := range s.tabs {
			if tab.id == id {
				return true
			}
		}
		return false
	})
}

func availableID(candidate int64, used func(int64) bool) int64 {
	for {
		if candidate > math.MaxInt32 {
			candidate = 0
		}
		if !used(candidate) {
			return candidate
		}
		candidate++
	}
}

func (s *spreadsheetRecord) response() object {
	tabs := make([]object, 0, len(s.tabs))
	for index, tab := range s.tabs {
		props := object{"sheetId": tab.id, "title": tab.title, "index": index, "sheetType": "GRID"}
		if tab.objectSheet {
			props["sheetType"] = "OBJECT"
		} else {
			props["gridProperties"] = object{"rowCount": tab.rows, "columnCount": tab.cols}
		}
		entry := object{"properties": props}
		if len(tab.charts) != 0 {
			entry["charts"] = tab.charts
		}
		tabs = append(tabs, entry)
	}
	return object{
		"spreadsheetId":  s.id,
		"spreadsheetUrl": "https://docs.google.com/spreadsheets/d/" + s.id + "/edit",
		"properties":     object{"title": s.title},
		"sheets":         tabs,
	}
}
