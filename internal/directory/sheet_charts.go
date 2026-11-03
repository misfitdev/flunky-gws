package directory

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

func (d *Directory) batchUpdateSpreadsheet(r *http.Request, id string) (any, int, error) {
	sheet := d.spreadsheets[id]
	if sheet == nil {
		return nil, 0, missing("spreadsheet not found")
	}
	body, err := decode(r)
	if err != nil {
		return nil, 0, err
	}
	if err := checkInputFields(body, "sheets:BatchUpdateSpreadsheetRequest", "requests", "includeSpreadsheetInResponse", "responseIncludeGridData"); err != nil {
		return nil, 0, err
	}
	if lenAny(body["responseRanges"]) > 0 || body["commentsViewMode"] != nil {
		return nil, 0, unsupported("batch response range/comment selection is not implemented")
	}
	for _, field := range []string{"includeSpreadsheetInResponse", "responseIncludeGridData"} {
		if raw, ok := body[field]; ok {
			if _, valid := raw.(bool); !valid {
				return nil, 0, bad("invalid " + field)
			}
		}
	}
	requests := []any{}
	if raw, ok := body["requests"]; ok {
		var valid bool
		requests, valid = raw.([]any)
		if !valid {
			return nil, 0, bad("requests must be an array")
		}
	}
	// Apply the ordered batch to a detached copy. This validates later requests
	// against earlier ones without leaking any part of a rejected batch.
	raw, err := json.Marshal(sheet)
	if err != nil {
		return nil, 0, err
	}
	var staged spreadsheetRecord
	if err := json.Unmarshal(raw, &staged); err != nil {
		return nil, 0, err
	}
	replies := make([]object, 0, len(requests))
	for _, raw := range requests {
		request, ok := raw.(map[string]any)
		if !ok || len(request) != 1 {
			return nil, 0, bad("each batch request must contain exactly one operation")
		}
		if err := checkInputFields(request, "sheets:Request", "addChart"); err != nil {
			return nil, 0, err
		}
		add, ok := request["addChart"].(map[string]any)
		if !ok {
			if _, exists := request["addChart"]; exists {
				return nil, 0, bad("invalid addChart request")
			}
			return nil, 0, unsupported("batch request is not implemented")
		}
		if err := checkInputFields(add, "sheets:AddChartRequest", "chart"); err != nil {
			return nil, 0, err
		}
		chart, ok := add["chart"].(map[string]any)
		if !ok {
			return nil, 0, bad("chart is required")
		}
		added, err := staged.addOrgChart(chart)
		if err != nil {
			return nil, 0, err
		}
		replies = append(replies, object{"addChart": object{"chart": added}})
	}
	d.spreadsheets[id] = &staged
	result := object{"spreadsheetId": id, "replies": replies}
	if body["includeSpreadsheetInResponse"] == true {
		if body["responseIncludeGridData"] == true {
			result["updatedSpreadsheet"] = staged.responseWithGrid()
		} else {
			result["updatedSpreadsheet"] = staged.response()
		}
	}
	return result, 200, nil
}

func lenAny(raw any) int { values, _ := raw.([]any); return len(values) }

func (s *spreadsheetRecord) addOrgChart(chart object) (object, error) {
	if err := checkInputFields(chart, "sheets:EmbeddedChart", "chartId", "spec", "position"); err != nil {
		return nil, err
	}
	for key := range chart {
		if key != "chartId" && key != "spec" && key != "position" {
			return nil, unsupported("embedded chart field is not implemented: " + key)
		}
	}
	spec, ok := chart["spec"].(map[string]any)
	if !ok {
		return nil, bad("chart spec is required")
	}
	org, ok := spec["orgChart"].(map[string]any)
	if !ok {
		return nil, unsupported("only org charts are implemented")
	}
	types := 0
	for field := range spec {
		if strings.HasSuffix(field, "Chart") {
			types++
		}
	}
	if types != 1 {
		return nil, bad("chart spec must select exactly one chart type")
	}
	if err := checkInputFields(spec, "sheets:ChartSpec", "title", "altText", "fontName", "orgChart"); err != nil {
		return nil, err
	}
	for key, value := range spec {
		switch key {
		case "orgChart":
		case "title", "altText", "fontName":
			if _, ok := value.(string); !ok {
				return nil, bad("invalid chart " + key)
			}
		default:
			return nil, unsupported("chart specification field is not implemented: " + key)
		}
	}
	for key := range org {
		switch key {
		case "nodeSize", "labels", "parentLabels", "tooltips":
		default:
			return nil, unsupported("org chart field is not implemented: " + key)
		}
	}
	if raw, ok := org["nodeSize"]; ok {
		if _, valid := raw.(string); !valid {
			return nil, bad("invalid org chart nodeSize")
		}
	}
	if size := str(org, "nodeSize"); size != "" && size != "SMALL" && size != "MEDIUM" && size != "LARGE" {
		return nil, bad("invalid org chart nodeSize")
	}
	labels, err := s.chartData(org["labels"])
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, cell := range labels {
		if cell == nil || cell == "" {
			continue
		}
		label := fmt.Sprint(cell)
		if seen[label] {
			return nil, bad("org chart labels must be unique")
		}
		seen[label] = true
	}
	for _, field := range []string{"parentLabels", "tooltips"} {
		if raw, ok := org[field]; ok {
			if _, err := s.chartData(raw); err != nil {
				return nil, err
			}
		}
	}
	position, ok := chart["position"].(map[string]any)
	if !ok {
		return nil, bad("chart position is required")
	}
	if len(position) != 1 {
		return nil, bad("chart position must select exactly one location")
	}
	if position["newSheet"] != true {
		if _, ok := position["newSheet"]; ok {
			return nil, bad("newSheet must be true")
		}
		return nil, unsupported("only org charts on new sheets are implemented")
	}
	chartID := s.nextChartID
	if raw, ok := chart["chartId"]; ok {
		var valid bool
		chartID, valid = integer(raw)
		if !valid || chartID < 0 {
			return nil, bad("invalid chartId")
		}
	}
	for _, tab := range s.tabs {
		for _, existing := range tab.charts {
			if existingID, ok := integer(existing["chartId"]); ok && existingID == chartID {
				return nil, bad("duplicate chartId")
			}
		}
	}
	s.nextChartID = max(s.nextChartID, chartID+1)
	newChart := clone(chart)
	newChart["chartId"] = chartID
	var title string
	for n := s.nextTabID; ; n++ {
		title = fmt.Sprintf("Chart %d", n)
		exists := false
		for _, tab := range s.tabs {
			if tab.title == title {
				exists = true
				break
			}
		}
		if !exists {
			break
		}
	}
	tab := &sheetTab{id: s.nextTabID, title: title, objectSheet: true}
	s.nextTabID++
	newChart["position"] = object{"sheetId": tab.id}
	tab.charts = []object{newChart}
	s.tabs = append(s.tabs, tab)
	return newChart, nil
}

func (s *spreadsheetRecord) chartData(raw any) ([]any, error) {
	data, ok := raw.(map[string]any)
	if !ok {
		return nil, bad("org chart source data is required")
	}
	if err := checkInputFields(data, "sheets:ChartData", "sourceRange"); err != nil {
		return nil, err
	}
	if len(data) != 1 {
		return nil, unsupported("only sourceRange chart data is implemented")
	}
	source, ok := data["sourceRange"].(map[string]any)
	if !ok {
		return nil, unsupported("only sourceRange chart data is implemented")
	}
	if err := checkInputFields(source, "sheets:ChartSourceRange", "sources"); err != nil {
		return nil, err
	}
	ranges, ok := source["sources"].([]any)
	if !ok || len(ranges) == 0 {
		return nil, bad("chart source ranges are required")
	}
	var cells []any
	for _, raw := range ranges {
		rangeData, ok := raw.(map[string]any)
		if !ok {
			return nil, bad("invalid chart source range")
		}
		if err := checkInputFields(rangeData, "sheets:GridRange", "sheetId", "startRowIndex", "endRowIndex", "startColumnIndex", "endColumnIndex"); err != nil {
			return nil, err
		}
		id := int64(0)
		if raw, ok := rangeData["sheetId"]; ok {
			var valid bool
			id, valid = integer(raw)
			if !valid {
				return nil, bad("invalid chart source sheetId")
			}
		}
		var tab *sheetTab
		for _, candidate := range s.tabs {
			if candidate.id == id {
				tab = candidate
				break
			}
		}
		if tab == nil || tab.objectSheet {
			return nil, bad("chart source sheet not found")
		}
		indices := map[string]int{"startRowIndex": 0, "endRowIndex": tab.rows, "startColumnIndex": 0, "endColumnIndex": tab.cols}
		for field := range indices {
			if raw, ok := rangeData[field]; ok {
				value, valid := integer(raw)
				if !valid || value < 0 {
					return nil, bad("invalid chart source index")
				}
				indices[field] = int(value)
			}
		}
		sr, er, sc, ec := indices["startRowIndex"], indices["endRowIndex"], indices["startColumnIndex"], indices["endColumnIndex"]
		if sr >= er || er > tab.rows || sc >= ec || ec > tab.cols || ec-sc != 1 {
			return nil, bad("org chart data must select one valid column")
		}
		for row := sr; row < min(er, len(tab.grid)); row++ {
			var value any
			if sc < len(tab.grid[row]) {
				value = tab.grid[row][sc]
			}
			cells = append(cells, value)
		}
	}
	return cells, nil
}
