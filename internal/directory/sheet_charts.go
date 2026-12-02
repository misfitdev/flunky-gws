package directory

import (
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/misfitdev/floci-gws/internal/responsefields"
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
	if err := checkInputFields(body, "sheets:BatchUpdateSpreadsheetRequest", "requests", "includeSpreadsheetInResponse", "responseIncludeGridData", "responseRanges"); err != nil {
		return nil, 0, err
	}
	if raw, present := body["responseRanges"]; present {
		ranges, ok := raw.([]any)
		if !ok {
			return nil, 0, bad("responseRanges must be an array of strings")
		}
		for _, value := range ranges {
			if _, ok := value.(string); !ok {
				return nil, 0, bad("responseRanges must be an array of strings")
			}
		}
		if len(ranges) > 0 {
			return nil, 0, unsupported("batch response range selection is not implemented")
		}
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
	// The supported operations add tabs and advance ID counters. Existing
	// grid data is read-only throughout the staged batch.
	staged := *sheet
	staged.tabs = slices.Clone(sheet.tabs)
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
	result := object{"spreadsheetId": id, "replies": replies}
	if body["includeSpreadsheetInResponse"] == true {
		if body["responseIncludeGridData"] == true && responsefields.Selects(r, "updatedSpreadsheet", "sheets", "data") {
			// Build before committing so a refused response leaves no change.
			updated, err := staged.responseWithGrid()
			if err != nil {
				return nil, 0, err
			}
			result["updatedSpreadsheet"] = updated
		} else {
			result["updatedSpreadsheet"] = staged.response()
		}
	}
	d.spreadsheets[id] = &staged
	return result, 200, nil
}

func (s *spreadsheetRecord) addOrgChart(chart object) (object, error) {
	if err := checkInputFields(chart, "sheets:EmbeddedChart", "chartId", "spec", "position"); err != nil {
		return nil, err
	}
	spec, ok := chart["spec"].(map[string]any)
	if !ok {
		return nil, bad("chart spec is required")
	}
	if err := checkInputFields(spec, "sheets:ChartSpec"); err != nil {
		return nil, err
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
	org, ok := spec["orgChart"].(map[string]any)
	if !ok {
		if _, present := spec["orgChart"]; present {
			return nil, bad("invalid orgChart specification")
		}
		return nil, unsupported("only org charts are implemented")
	}
	if err := checkInputFields(spec, "sheets:ChartSpec", "title", "altText", "fontName", "orgChart"); err != nil {
		return nil, err
	}
	for _, key := range []string{"title", "altText", "fontName"} {
		if raw, present := spec[key]; present {
			if _, ok := raw.(string); !ok {
				return nil, bad("invalid chart " + key)
			}
		}
	}
	if err := checkInputFields(org, "sheets:OrgChartSpec", "nodeSize", "labels", "parentLabels", "tooltips"); err != nil {
		return nil, err
	}
	if raw, ok := org["nodeSize"]; ok {
		if _, valid := raw.(string); !valid {
			return nil, bad("invalid org chart nodeSize")
		}
	}
	if size := str(org, "nodeSize"); size != "" && size != "SMALL" && size != "MEDIUM" && size != "LARGE" {
		return nil, bad("invalid org chart nodeSize")
	}
	seen := map[string]bool{}
	if err := s.visitChartData(org["labels"], func(cell any) error {
		label := fmt.Sprint(cell)
		if seen[label] {
			return bad("org chart labels must be unique")
		}
		seen[label] = true
		return nil
	}); err != nil {
		return nil, err
	}
	for _, field := range []string{"parentLabels", "tooltips"} {
		if raw, ok := org[field]; ok {
			if err := s.visitChartData(raw, nil); err != nil {
				return nil, err
			}
		}
	}
	position, ok := chart["position"].(map[string]any)
	if !ok {
		return nil, bad("chart position is required")
	}
	if err := checkInputFields(position, "sheets:EmbeddedObjectPosition"); err != nil {
		return nil, err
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
	chartExists := func(id int64) bool {
		for _, tab := range s.tabs {
			for _, existing := range tab.charts {
				if existingID, ok := integer(existing["chartId"]); ok && existingID == id {
					return true
				}
			}
		}
		return false
	}
	var chartID int64
	if raw, ok := chart["chartId"]; ok {
		var valid bool
		chartID, valid = integer(raw)
		if !valid || chartID < 0 {
			return nil, bad("invalid chartId")
		}
		if chartExists(chartID) {
			return nil, bad("duplicate chartId")
		}
	} else {
		chartID = availableID(s.nextChartID, chartExists)
	}
	s.nextChartID = max(s.nextChartID, chartID+1)
	newChart := clone(chart)
	newChart["chartId"] = chartID
	tabID := s.availableTabID()
	var title string
	for n := tabID; ; n++ {
		title = fmt.Sprintf("Chart %d", n)
		exists := false
		for _, tab := range s.tabs {
			if strings.EqualFold(tab.title, title) {
				exists = true
				break
			}
		}
		if !exists {
			break
		}
	}
	tab := &sheetTab{id: tabID, title: title, objectSheet: true}
	s.nextTabID = max(s.nextTabID, tabID+1)
	newChart["position"] = object{"sheetId": tab.id}
	tab.charts = []object{newChart}
	s.tabs = append(s.tabs, tab)
	return newChart, nil
}

func (s *spreadsheetRecord) visitChartData(raw any, visit func(any) error) error {
	data, ok := raw.(map[string]any)
	if !ok {
		return bad("org chart source data is required")
	}
	if err := checkInputFields(data, "sheets:ChartData", "sourceRange"); err != nil {
		return err
	}
	if len(data) != 1 {
		return unsupported("only sourceRange chart data is implemented")
	}
	source, ok := data["sourceRange"].(map[string]any)
	if !ok {
		return bad("invalid chart sourceRange")
	}
	if err := checkInputFields(source, "sheets:ChartSourceRange", "sources"); err != nil {
		return err
	}
	ranges, ok := source["sources"].([]any)
	if !ok || len(ranges) == 0 {
		return bad("chart source ranges are required")
	}
	canUseRows, canUseColumns := true, true
	for _, raw := range ranges {
		rangeData, ok := raw.(map[string]any)
		if !ok {
			return bad("invalid chart source range")
		}
		if err := checkInputFields(rangeData, "sheets:GridRange", "sheetId", "startRowIndex", "endRowIndex", "startColumnIndex", "endColumnIndex"); err != nil {
			return err
		}
		id := int64(0)
		if raw, ok := rangeData["sheetId"]; ok {
			var valid bool
			id, valid = integer(raw)
			if !valid {
				return bad("invalid chart source sheetId")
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
			return bad("chart source sheet not found")
		}
		indices := map[string]int{"startRowIndex": 0, "endRowIndex": tab.rows, "startColumnIndex": 0, "endColumnIndex": tab.cols}
		for field := range indices {
			if raw, ok := rangeData[field]; ok {
				value, valid := integer(raw)
				if !valid || value < 0 {
					return bad("invalid chart source index")
				}
				indices[field] = int(value)
			}
		}
		sr, er, sc, ec := indices["startRowIndex"], indices["endRowIndex"], indices["startColumnIndex"], indices["endColumnIndex"]
		if sr >= er || er > tab.rows || sc >= ec || ec > tab.cols {
			return bad("invalid chart source range bounds")
		}
		singleRow, singleColumn := er-sr == 1, ec-sc == 1
		if !singleRow && !singleColumn {
			return bad("org chart data must select a single row or column")
		}
		// A single cell is compatible with either orientation.
		canUseRows = canUseRows && singleRow
		canUseColumns = canUseColumns && singleColumn
		if !canUseRows && !canUseColumns {
			return bad("org chart source ranges must have the same orientation")
		}
		if visit == nil {
			continue
		}
		for row := sr; row < min(er, len(tab.grid)); row++ {
			for col := sc; col < min(ec, len(tab.grid[row])); col++ {
				cell := tab.grid[row][col]
				if cell != nil && cell != "" {
					if err := visit(cell); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}
