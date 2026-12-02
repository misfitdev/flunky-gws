package directory

import (
	"fmt"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

func integer(raw any) (int64, bool) {
	if value, ok := raw.(int64); ok {
		return value, value >= math.MinInt32 && value <= math.MaxInt32
	}
	if value, ok := raw.(int); ok {
		return int64(value), value >= math.MinInt32 && value <= math.MaxInt32
	}
	value, ok := raw.(float64)
	if !ok || math.IsNaN(value) || math.IsInf(value, 0) || value != math.Trunc(value) || value < math.MinInt32 || value > math.MaxInt32 {
		return 0, false
	}
	return int64(value), true
}

type a1Range struct {
	tab                                *sheetTab
	startRow, endRow, startCol, endCol int
	anchorOnly                         bool
}

var cellPattern = regexp.MustCompile(`^(?:\$?([A-Za-z]+))?(?:\$?([0-9]+))?$`)
var simpleSheetTitle = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
var r1c1Range = regexp.MustCompile(`^([^!]+!)?R[0-9]+C[0-9]+(:R[0-9]+C[0-9]+)?$`)

func validateSheetsQuery(r *http.Request) error {
	if err := responseFormat(r, "media", "proto"); err != nil {
		return err
	}
	for _, field := range []string{"includeGridData", "includeValuesInResponse", "excludeTablesInBandedRanges"} {
		if value := r.URL.Query().Get(field); value != "" && value != "true" && value != "false" {
			return bad("invalid boolean query parameter: " + field)
		}
	}
	for _, field := range []string{"dateTimeRenderOption", "responseDateTimeRenderOption"} {
		if value := r.URL.Query().Get(field); value != "" && value != "SERIAL_NUMBER" && value != "FORMATTED_STRING" {
			return bad("invalid date-time render option")
		}
	}
	if value := r.URL.Query().Get("commentsViewMode"); value != "" && value != "COMMENTS_VIEW_MODE_OMITTED" {
		return unsupported("spreadsheet comment views are not implemented")
	}
	return nil
}

func splitSheetRange(raw string) (string, string, bool, error) {
	if strings.HasPrefix(raw, "'") {
		var name strings.Builder
		for i := 1; i < len(raw); i++ {
			if raw[i] != '\'' {
				name.WriteByte(raw[i])
				continue
			}
			if i+1 < len(raw) && raw[i+1] == '\'' {
				name.WriteByte('\'')
				i++
				continue
			}
			if i == len(raw)-1 {
				return name.String(), "", true, nil
			}
			if raw[i+1] == '!' {
				return name.String(), raw[i+2:], true, nil
			}
			return "", "", false, bad("invalid quoted sheet name")
		}
		return "", "", false, bad("unterminated quoted sheet name")
	}
	name, cells, ok := strings.Cut(raw, "!")
	if ok {
		return name, cells, true, nil
	}
	return "", raw, false, nil
}

func parseA1Part(raw string) (row, col int, hasRow, hasCol bool, err error) {
	match := cellPattern.FindStringSubmatch(raw)
	if match == nil || (match[1] == "" && match[2] == "") {
		err = bad("invalid A1 range")
		return
	}
	if match[1] != "" {
		hasCol = true
		for _, ch := range strings.ToUpper(match[1]) {
			col = col*26 + int(ch-'A'+1)
			if col > 18278 {
				err = bad("column exceeds spreadsheet limit")
				return
			}
		}
		col--
	}
	if match[2] != "" {
		hasRow = true
		n, e := strconv.ParseInt(match[2], 10, 32)
		if e != nil || n < 1 {
			err = bad("invalid A1 row")
			return
		}
		row = int(n) - 1
	}
	return
}

func (s *spreadsheetRecord) parseRange(raw string) (a1Range, error) {
	if raw == "" {
		return a1Range{}, bad("range is required")
	}
	if r1c1Range.MatchString(raw) {
		return a1Range{}, unsupported("R1C1 notation is not implemented")
	}
	title, cells, qualified, err := splitSheetRange(raw)
	if err != nil {
		return a1Range{}, err
	}
	var tab *sheetTab
	if !qualified {
		_, _, row, col, parseErr := parseA1Part(raw)
		for _, candidate := range s.tabs {
			if candidate.title == raw && !(parseErr == nil && row && col) {
				title, cells, qualified = raw, "", true
				break
			}
		}
	}
	for _, candidate := range s.tabs {
		if qualified && candidate.title == title || !qualified && !candidate.objectSheet {
			tab = candidate
			break
		}
	}
	if tab == nil {
		return a1Range{}, bad("unknown sheet")
	}
	if tab.objectSheet {
		return a1Range{}, bad("sheet has no grid")
	}
	if qualified && cells == "" {
		if strings.HasSuffix(raw, "!") {
			return a1Range{}, bad("range is missing after sheet name")
		}
		return a1Range{tab: tab, endRow: tab.rows, endCol: tab.cols}, nil
	}
	first, last, hasEnd := strings.Cut(cells, ":")
	row, col, hasRow, hasCol, err := parseA1Part(first)
	if err != nil {
		return a1Range{}, err
	}
	if !hasEnd && (!hasRow || !hasCol) {
		return a1Range{}, bad("row and column ranges require a colon")
	}
	endRow, endCol := tab.rows, tab.cols
	if hasRow {
		endRow = row + 1
	}
	if hasCol {
		endCol = col + 1
	}
	if hasEnd {
		lastRow, lastCol, lastHasRow, lastHasCol, e := parseA1Part(last)
		if e != nil {
			return a1Range{}, e
		}
		if hasRow != lastHasRow && hasCol != lastHasCol {
			return a1Range{}, bad("invalid mixed A1 range")
		}
		endRow, endCol = tab.rows, tab.cols
		if lastHasRow {
			endRow = lastRow + 1
		}
		if lastHasCol {
			endCol = lastCol + 1
		}
		if endRow <= row || endCol <= col {
			return a1Range{}, bad("reversed A1 range")
		}
	}
	return a1Range{tab: tab, startRow: row, endRow: endRow, startCol: col, endCol: endCol, anchorOnly: !hasEnd && hasRow && hasCol}, nil
}

func columnName(col int) string {
	var out string
	for col++; col > 0; col = (col - 1) / 26 {
		out = string(rune('A'+(col-1)%26)) + out
	}
	return out
}

func (a a1Range) bounded() a1Range {
	a.endRow = min(a.endRow, a.tab.rows)
	a.endCol = min(a.endCol, a.tab.cols)
	return a
}

func (a a1Range) name() string {
	title := a.tab.title
	_, _, hasRow, hasCol, err := parseA1Part(title)
	if !simpleSheetTitle.MatchString(title) || (err == nil && hasRow && hasCol) {
		title = "'" + strings.ReplaceAll(title, "'", "''") + "'"
	}
	start := columnName(a.startCol) + strconv.Itoa(a.startRow+1)
	end := columnName(max(a.startCol, a.endCol-1)) + strconv.Itoa(max(a.startRow+1, a.endRow))
	if start == end {
		return title + "!" + start
	}
	return title + "!" + start + ":" + end
}

func dimension(raw string) (string, error) {
	if raw == "" || raw == "ROWS" {
		return "ROWS", nil
	}
	if raw == "COLUMNS" {
		return raw, nil
	}
	return "", bad("invalid majorDimension")
}

func renderOption(raw string) (string, error) {
	if raw == "" {
		return "FORMATTED_VALUE", nil
	}
	switch raw {
	case "FORMATTED_VALUE", "UNFORMATTED_VALUE", "FORMULA":
		return raw, nil
	default:
		return "", bad("invalid value render option")
	}
}

func (d *Directory) sheetValuesRoute(r *http.Request, id, path string) (any, int, error) {
	sheet := d.spreadsheets[id]
	if sheet == nil {
		return nil, 0, missing("spreadsheet not found")
	}
	clear := strings.HasSuffix(path, ":clear")
	if clear {
		path = strings.TrimSuffix(path, ":clear")
	}
	selected, err := sheet.parseRange(path)
	if err != nil {
		return nil, 0, err
	}
	if selected.startRow >= selected.tab.rows || selected.startCol >= selected.tab.cols {
		return nil, 0, bad("range exceeds grid limits")
	}
	switch {
	case clear && r.Method == http.MethodPost:
		// Empty-body requests and the official client's {} are both valid.
		if r.Body != nil && r.ContentLength != 0 {
			if body, err := decode(r); err != nil {
				return nil, 0, err
			} else if len(body) > 0 {
				return nil, 0, bad("clear request body must be empty")
			}
		}
		selected = selected.bounded()
		selected.clear()
		return object{"spreadsheetId": id, "clearedRange": selected.name()}, 200, nil
	case !clear && r.Method == http.MethodPut:
		option := r.URL.Query().Get("valueInputOption")
		if option == "USER_ENTERED" {
			return nil, 0, unsupported("USER_ENTERED parsing and formula evaluation are not implemented")
		}
		if option != "RAW" {
			return nil, 0, bad("valueInputOption must be RAW or USER_ENTERED")
		}
		responseRender, err := renderOption(r.URL.Query().Get("responseValueRenderOption"))
		if err != nil {
			return nil, 0, err
		}
		body, err := decode(r)
		if err != nil {
			return nil, 0, err
		}
		if err := checkInputFields(body, "sheets:ValueRange", "range", "majorDimension", "values"); err != nil {
			return nil, 0, err
		}
		for _, field := range []string{"range", "majorDimension"} {
			if raw, ok := body[field]; ok && raw != nil {
				if _, valid := raw.(string); !valid {
					return nil, 0, bad("invalid " + field)
				}
			}
		}
		if raw := str(body, "range"); raw != "" {
			bodyRange, err := sheet.parseRange(raw)
			if err != nil {
				return nil, 0, err
			}
			// Google's response to a body range that differs from the URL
			// range is unverified, so refuse it rather than pick a winner.
			// Compare parsed ranges: A1 and A1:A1 share a name but A1 expands.
			if bodyRange != selected {
				return nil, 0, unsupported("a body range different from the request URL range is not implemented")
			}
		}
		major, err := dimension(str(body, "majorDimension"))
		if err != nil {
			return nil, 0, err
		}
		lines, width, err := inputValues(body["values"])
		if err != nil {
			return nil, 0, err
		}
		stats, err := selected.update(lines, width, major == "COLUMNS")
		if err != nil {
			return nil, 0, err
		}
		result := object{"spreadsheetId": id, "updatedRange": stats.area.name(), "updatedRows": stats.rows, "updatedColumns": stats.cols, "updatedCells": stats.cells}
		if r.URL.Query().Get("includeValuesInResponse") == "true" {
			area := selected.bounded()
			if selected.anchorOnly {
				area = stats.area
			}
			result["updatedData"] = area.valueRange("ROWS", responseRender)
		}
		return result, 200, nil
	case !clear && r.Method == http.MethodGet:
		major, err := dimension(r.URL.Query().Get("majorDimension"))
		if err != nil {
			return nil, 0, err
		}
		render, err := renderOption(r.URL.Query().Get("valueRenderOption"))
		if err != nil {
			return nil, 0, err
		}
		return selected.bounded().valueRange(major, render), 200, nil
	default:
		return nil, 0, unsupported("Sheets values method is not implemented")
	}
}

func inputValues(raw any) ([][]any, int, error) {
	if raw == nil {
		return nil, 0, nil
	}
	outer, ok := raw.([]any)
	if !ok {
		return nil, 0, bad("values must be an array of arrays")
	}
	lines := make([][]any, len(outer))
	width := 0
	for i, raw := range outer {
		line, ok := raw.([]any)
		if !ok {
			return nil, 0, bad("invalid values row")
		}
		for _, cell := range line {
			switch cell.(type) {
			case nil, string, bool, float64:
			default:
				return nil, 0, bad("cell values must be strings, numbers, or booleans")
			}
		}
		lines[i] = line
		width = max(width, len(line))
	}
	return lines, width, nil
}

type updateStats struct {
	rows, cols, cells int
	area              a1Range
}

func (a a1Range) update(lines [][]any, width int, columns bool) (updateStats, error) {
	stats := updateStats{area: a}
	numRows, numCols := len(lines), width
	if columns {
		numRows, numCols = width, len(lines)
		if numRows == 0 {
			numCols = 0
		}
	}
	if numRows > a.tab.rows-a.startRow || numCols > a.tab.cols-a.startCol {
		return stats, bad("values exceed grid limits")
	}
	if !a.anchorOnly && (numRows > a.endRow-a.startRow || numCols > a.endCol-a.startCol) {
		return stats, bad("values exceed requested range")
	}
	stats.area.endRow = a.startRow + max(1, numRows)
	stats.area.endCol = a.startCol + max(1, numCols)
	touchedRows, touchedCols := map[int]bool{}, map[int]bool{}
	for lineIndex, line := range lines {
		for cellIndex, cell := range line {
			if cell == nil {
				continue
			}
			rowOffset, colOffset := lineIndex, cellIndex
			if columns {
				rowOffset, colOffset = cellIndex, lineIndex
			}
			row, col := a.startRow+rowOffset, a.startCol+colOffset
			for len(a.tab.grid) <= row {
				a.tab.grid = append(a.tab.grid, nil)
			}
			for len(a.tab.grid[row]) <= col {
				a.tab.grid[row] = append(a.tab.grid[row], nil)
			}
			if text, ok := cell.(string); ok && text == "" {
				cell = nil
			}
			a.tab.grid[row][col] = cell
			stats.cells++
			touchedRows[rowOffset], touchedCols[colOffset] = true, true
		}
	}
	stats.rows, stats.cols = len(touchedRows), len(touchedCols)
	return stats, nil
}

func (a a1Range) clear() {
	for row := a.startRow; row < min(a.endRow, len(a.tab.grid)); row++ {
		for col := a.startCol; col < min(a.endCol, len(a.tab.grid[row])); col++ {
			a.tab.grid[row][col] = nil
		}
		// Drop cleared trailing cells so later reads do not walk them.
		a.tab.grid[row] = populatedCells(a.tab.grid[row])
	}
	a.tab.grid = populatedRows(a.tab.grid)
}

func renderCell(value any, option string) any {
	if value == nil {
		return ""
	}
	if option == "FORMATTED_VALUE" {
		switch cell := value.(type) {
		case float64:
			return strconv.FormatFloat(cell, 'f', -1, 64)
		case bool:
			if cell {
				return "TRUE"
			}
			return "FALSE"
		}
	}
	return value
}

func (a a1Range) valueRange(major, render string) object {
	result := object{"range": a.name(), "majorDimension": major}
	var values [][]any
	for row := a.startRow; row < min(a.endRow, len(a.tab.grid)); row++ {
		line := a.tab.grid[row]
		for col := a.startCol; col < min(a.endCol, len(line)); col++ {
			cell := line[col]
			if cell == nil || cell == "" {
				continue
			}
			outer, inner := row-a.startRow, col-a.startCol
			if major == "COLUMNS" {
				outer, inner = inner, outer
			}
			for len(values) <= outer {
				values = append(values, []any{})
			}
			for len(values[outer]) < inner {
				values[outer] = append(values[outer], "")
			}
			values[outer] = append(values[outer], renderCell(cell, render))
		}
	}
	if len(values) > 0 {
		result["values"] = values
	}
	return result
}

// maxGridReadbackPositions bounds includeGridData output. Every row and every
// cell position up to the last stored value is serialized even when empty, so
// one distant or wide value would otherwise produce a response proportional to
// its position while the state lock is held.
const maxGridReadbackPositions = 1_000_000

// populatedRows returns the rows up to and including the last row holding a
// value. values.clear leaves nil cells behind, so trailing rows can be empty.
func populatedRows(grid [][]any) [][]any {
	for last := len(grid) - 1; last >= 0; last-- {
		for _, cell := range grid[last] {
			if cell != nil {
				return grid[:last+1]
			}
		}
	}
	return nil
}

// populatedCells drops trailing nil cells, which values.clear leaves behind.
func populatedCells(cells []any) []any {
	last := len(cells) - 1
	for last >= 0 && cells[last] == nil {
		last--
	}
	return cells[:last+1]
}

func (s *spreadsheetRecord) responseWithGrid() (object, error) {
	total := 0
	for _, tab := range s.tabs {
		if tab.objectSheet {
			continue
		}
		for _, cells := range populatedRows(tab.grid) {
			total += 1 + len(populatedCells(cells))
		}
	}
	if total > maxGridReadbackPositions {
		return nil, unsupported(fmt.Sprintf("includeGridData for more than %d row and cell positions is not implemented; read values with spreadsheets.values.get", maxGridReadbackPositions))
	}
	response := s.response()
	tabs := response["sheets"].([]object)
	for i, tab := range s.tabs {
		grid := populatedRows(tab.grid)
		if tab.objectSheet || len(grid) == 0 {
			continue
		}
		// A full-sheet read has one GridData block. Keep each row's
		// position without allocating a separate map for every empty row.
		emptyRow := struct {
			Values [0]struct{} `json:"values"`
		}{}
		rowData := make([]any, len(grid))
		for row, cells := range grid {
			cells = populatedCells(cells)
			if len(cells) == 0 {
				rowData[row] = emptyRow
				continue
			}
			values := make([]object, len(cells))
			for col, cell := range cells {
				values[col] = object{}
				if cell == nil {
					continue
				}
				var key string
				switch cell.(type) {
				case string:
					key = "stringValue"
				case bool:
					key = "boolValue"
				case float64:
					key = "numberValue"
				default:
					continue
				}
				values[col] = object{"userEnteredValue": object{key: cell}, "effectiveValue": object{key: cell}, "formattedValue": fmt.Sprint(renderCell(cell, "FORMATTED_VALUE"))}
			}
			rowData[row] = object{"values": values}
		}
		tabs[i]["data"] = []object{{"rowData": rowData}}
	}
	return response, nil
}
