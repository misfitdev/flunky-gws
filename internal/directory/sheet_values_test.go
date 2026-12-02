package directory

import "testing"

func FuzzA1RangeParsing(f *testing.F) {
	for _, input := range []string{"Sheet1!A1", "A1:C2", "Sheet1!A:C", "Sheet1!1:2", "'Team''s ! Data'!$B$2:C3", "Sheet1!A1:A1", "R1C1:R2C2", "Sheet1!A0", "Sheet1!ZZZZ999999999999999"} {
		f.Add(input)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		if len(raw) > 4096 {
			t.Skip()
		}
		sheet := spreadsheetRecord{tabs: []*sheetTab{{id: 0, title: "Sheet1", rows: 1000, cols: 26}, {id: 1, title: "Team's ! Data", rows: 8, cols: 4}}}
		area, err := sheet.parseRange(raw)
		if err != nil {
			return
		}
		if area.tab == nil || area.startRow < 0 || area.startCol < 0 || area.endRow <= area.startRow || area.endCol <= area.startCol {
			t.Fatalf("invalid successful parse: %#v", area)
		}
		if area.startRow < area.tab.rows && area.startCol < area.tab.cols {
			_ = area.bounded().name()
			_ = area.bounded().valueRange("ROWS", "UNFORMATTED_VALUE")
		}
	})
}

func TestSheetsColumnMajorRejectsWideRaggedInputBeforeWriting(t *testing.T) {
	columns := make([]any, 1024)
	for i := range columns {
		columns[i] = []any{}
	}
	column := make([]any, 2048)
	column[len(column)-1] = "out of range"
	columns[len(columns)-1] = column
	lines, width, err := inputValues(columns)
	if err != nil {
		t.Fatal(err)
	}
	tab := &sheetTab{rows: 1000, cols: 26, grid: [][]any{{"keep"}}}
	area := a1Range{tab: tab, endRow: 1000, endCol: 26}
	if _, err := area.update(lines, width, true); err == nil {
		t.Fatal("oversized column-major input accepted")
	}
	if len(tab.grid) != 1 || len(tab.grid[0]) != 1 || tab.grid[0][0] != "keep" {
		t.Fatalf("rejected update changed grid: %v", tab.grid)
	}
}

func TestSheetsSparseColumnReadPreservesHoles(t *testing.T) {
	grid := make([][]any, 4096)
	grid[0] = make([]any, 1024)
	grid[0][1023] = "far column"
	grid[4095] = []any{"late row"}
	tab := &sheetTab{title: "Sparse", rows: len(grid), cols: len(grid[0]), grid: grid}
	area := a1Range{tab: tab, endRow: tab.rows, endCol: tab.cols}
	values, ok := area.valueRange("COLUMNS", "UNFORMATTED_VALUE")["values"].([][]any)
	if !ok || len(values) != 1024 || len(values[0]) != 4096 || len(values[1023]) != 1 || len(values[512]) != 0 ||
		values[0][0] != "" || values[0][4095] != "late row" || values[1023][0] != "far column" {
		t.Fatal("unexpected sparse column-major response")
	}
}

func TestSheetsGridReadbackPositionBoundary(t *testing.T) {
	grid := make([][]any, maxGridReadbackPositions)
	grid[len(grid)-2] = []any{"last"}
	tab := &sheetTab{grid: grid}
	sheet := &spreadsheetRecord{tabs: []*sheetTab{tab}}
	if sheet.gridReadbackExceedsLimit() {
		t.Fatal("grid at the position limit was rejected")
	}
	grid[len(grid)-1] = grid[len(grid)-2]
	grid[len(grid)-2] = nil
	if !sheet.gridReadbackExceedsLimit() {
		t.Fatal("grid one position past the limit was accepted")
	}
}

func TestSheetsClearTrimsStoredGrid(t *testing.T) {
	tab := &sheetTab{grid: [][]any{{"keep", "clear"}, nil, {nil, "clear"}}}
	a1Range{tab: tab, startCol: 1, endCol: 2, endRow: 3}.clear()
	if len(tab.grid) != 1 || len(tab.grid[0]) != 1 || tab.grid[0][0] != "keep" {
		t.Fatalf("clear left unpopulated positions in storage: %#v", tab.grid)
	}
}
