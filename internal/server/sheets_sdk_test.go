package server_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/misfitdev/floci-gws/internal/server"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
	"google.golang.org/api/sheets/v4"
)

func TestOfficialSheetsRejectedCreatePreservesState(t *testing.T) {
	handler, err := server.HandlerForOrganization("example.test")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(handler)
	defer srv.Close()
	api, err := sheets.NewService(context.Background(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	snapshot := func() string {
		t.Helper()
		response, err := http.Get(srv.URL + "/_floci/state")
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		raw, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != http.StatusOK {
			t.Fatalf("snapshot: %s %v", response.Status, err)
		}
		return string(raw)
	}
	before := snapshot()
	_, err = api.Spreadsheets.Create(&sheets.Spreadsheet{Sheets: []*sheets.Sheet{
		{Properties: &sheets.SheetProperties{Title: "Duplicate"}},
		{Properties: &sheets.SheetProperties{Title: "Duplicate"}},
	}}).Do()
	wantErrorCode(t, err, 400)
	if snapshot() != before {
		t.Fatal("rejected spreadsheet creation changed state")
	}
}

func TestOfficialSheetsOrgChartWorkflow(t *testing.T) {
	srv := httptest.NewServer(server.Handler())
	defer srv.Close()
	api, err := sheets.NewService(context.Background(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	created, err := api.Spreadsheets.Create(&sheets.Spreadsheet{Properties: &sheets.SpreadsheetProperties{Title: "Organization"}}).Do()
	if err != nil || created.SpreadsheetId == "" || len(created.Sheets) != 1 {
		t.Fatalf("create: %#v, %v", created, err)
	}
	id := created.SpreadsheetId
	rangeName := "Sheet1!A1:C2"
	updated, err := api.Spreadsheets.Values.Update(id, "Sheet1!A1", &sheets.ValueRange{Values: [][]interface{}{{"Name", "Manager", "Role"}, {"Ada", "Sam", "Engineer"}}}).ValueInputOption("RAW").Do()
	if err != nil || updated.UpdatedCells != 6 {
		t.Fatalf("update: %#v, %v", updated, err)
	}
	values, err := api.Spreadsheets.Values.Get(id, rangeName).Do()
	if err != nil || len(values.Values) != 2 || values.Values[1][2] != "Engineer" {
		t.Fatalf("values: %#v, %v", values, err)
	}
	chart, err := api.Spreadsheets.BatchUpdate(id, &sheets.BatchUpdateSpreadsheetRequest{Requests: []*sheets.Request{{AddChart: &sheets.AddChartRequest{Chart: &sheets.EmbeddedChart{Spec: &sheets.ChartSpec{Title: "Org", OrgChart: &sheets.OrgChartSpec{Labels: chartSource(0, 0)}}, Position: &sheets.EmbeddedObjectPosition{NewSheet: true}}}}}}).Do()
	if err != nil || len(chart.Replies) != 1 || chart.Replies[0].AddChart == nil {
		t.Fatalf("add chart: %#v, %v", chart, err)
	}
	readback, err := api.Spreadsheets.Get(id).Do()
	if err != nil || len(readback.Sheets) != 2 || len(readback.Sheets[1].Charts) != 1 || readback.Sheets[1].Charts[0].Spec.OrgChart == nil {
		t.Fatalf("chart readback: %#v, %v", readback, err)
	}
	cleared, err := api.Spreadsheets.Values.Clear(id, "Sheet1!B2:C2", &sheets.ClearValuesRequest{}).Do()
	if err != nil || cleared.ClearedRange == "" {
		t.Fatalf("clear: %#v, %v", cleared, err)
	}
	values, err = api.Spreadsheets.Values.Get(id, rangeName).Do()
	if err != nil || len(values.Values) != 2 || len(values.Values[1]) != 1 || values.Values[1][0] != "Ada" {
		t.Fatalf("clear readback: %#v, %v", values, err)
	}
	if _, err := api.Spreadsheets.Values.Update(id, "Sheet1!A3:C", &sheets.ValueRange{Values: [][]interface{}{{"Lee", "Ada", "Lead"}}}).ValueInputOption("RAW").Do(); err != nil {
		t.Fatalf("open-ended update: %v", err)
	}
	values, err = api.Spreadsheets.Values.Get(id, "Sheet1!A3:C").Do()
	if err != nil || len(values.Values) != 1 || values.Values[0][2] != "Lead" {
		t.Fatalf("open-ended readback: %#v, %v", values, err)
	}
	_, err = api.Spreadsheets.Get("missing").Do()
	var apiErr *googleapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != 404 {
		t.Fatalf("missing spreadsheet: %v", err)
	}
	_, err = api.Spreadsheets.BatchUpdate(id, &sheets.BatchUpdateSpreadsheetRequest{Requests: []*sheets.Request{{DeleteSheet: &sheets.DeleteSheetRequest{SheetId: created.Sheets[0].Properties.SheetId}}}}).Do()
	if !errors.As(err, &apiErr) || apiErr.Code != 501 {
		t.Fatalf("unsupported operation: %v", err)
	}
}

func chartSource(sheetID, column int64) *sheets.ChartData {
	return &sheets.ChartData{SourceRange: &sheets.ChartSourceRange{Sources: []*sheets.GridRange{{SheetId: sheetID, StartRowIndex: 1, EndRowIndex: 500, StartColumnIndex: column, EndColumnIndex: column + 1}}}}
}

func sheetsClient(t *testing.T) (*sheets.Service, func()) {
	t.Helper()
	srv := httptest.NewServer(server.Handler())
	api, err := sheets.NewService(context.Background(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		srv.Close()
		t.Fatal(err)
	}
	return api, srv.Close
}

func TestOfficialSheetsSparseValuesAndDimensions(t *testing.T) {
	api, done := sheetsClient(t)
	defer done()
	created, err := api.Spreadsheets.Create(&sheets.Spreadsheet{Properties: &sheets.SpreadsheetProperties{Title: "Sparse"}, Sheets: []*sheets.Sheet{{Properties: &sheets.SheetProperties{SheetId: 42, Title: "Team's ! Data", GridProperties: &sheets.GridProperties{RowCount: 8, ColumnCount: 4}}}}}).Do()
	if err != nil || created.Sheets[0].Properties.SheetId != 42 || created.Sheets[0].Properties.GridProperties.RowCount != 8 {
		t.Fatalf("create properties: %#v %v", created, err)
	}
	id := created.SpreadsheetId
	prefix := "'Team''s ! Data'!"
	updated, err := api.Spreadsheets.Values.Update(id, prefix+"B2", &sheets.ValueRange{Values: [][]interface{}{{"keep", true}, {12.5, "old"}}}).ValueInputOption("RAW").IncludeValuesInResponse(true).Do()
	if err != nil || updated.UpdatedRange != prefix+"B2:C3" || updated.UpdatedCells != 4 || updated.UpdatedData == nil {
		t.Fatalf("anchor response: %#v %v", updated, err)
	}
	if updated.UpdatedData.Values[0][1] != "TRUE" || updated.UpdatedData.Values[1][0] != "12.5" {
		t.Fatalf("formatted response: %#v", updated.UpdatedData)
	}
	updated, err = api.Spreadsheets.Values.Update(id, prefix+"A1:C3", &sheets.ValueRange{MajorDimension: "COLUMNS", Values: [][]interface{}{{nil, "Alice", ""}, {}, {"Boss", nil, "Tooltip"}}}).ValueInputOption("RAW").IncludeValuesInResponse(true).ResponseValueRenderOption("UNFORMATTED_VALUE").Do()
	if err != nil || updated.UpdatedRows != 3 || updated.UpdatedColumns != 2 || updated.UpdatedCells != 4 {
		t.Fatalf("sparse statistics: %#v %v", updated, err)
	}
	read, err := api.Spreadsheets.Values.Get(id, prefix+"A1:C3").ValueRenderOption("UNFORMATTED_VALUE").Do()
	if err != nil || len(read.Values) != 3 || read.Values[1][1] != "keep" || read.Values[1][2] != true || read.Values[2][1] != 12.5 || read.Values[2][0] != "" {
		t.Fatalf("sparse readback: %#v %v", read, err)
	}
	columns, err := api.Spreadsheets.Values.Get(id, prefix+"A1:C3").MajorDimension("COLUMNS").ValueRenderOption("UNFORMATTED_VALUE").Do()
	if err != nil || len(columns.Values) != 3 || len(columns.Values[0]) != 2 || columns.Values[0][1] != "Alice" || columns.Values[2][1] != true {
		t.Fatalf("column readback: %#v %v", columns, err)
	}
	for _, test := range []struct {
		name, rangeName, option string
		body                    *sheets.ValueRange
		code                    int
	}{
		{"object cell", prefix + "A1", "RAW", &sheets.ValueRange{Values: [][]interface{}{{"bad", map[string]any{"x": 1}}}}, 400},
		{"invalid dimension", prefix + "A1", "RAW", &sheets.ValueRange{MajorDimension: "INVALID", Values: [][]interface{}{{"bad"}}}, 400},
		{"grid overflow", prefix + "D8", "RAW", &sheets.ValueRange{Values: [][]interface{}{{"bad", "overflow"}}}, 400},
		{"bounded overflow", prefix + "A1:A2", "RAW", &sheets.ValueRange{Values: [][]interface{}{{"bad", "overflow"}}}, 400},
		{"unmodeled input parser", prefix + "A1", "USER_ENTERED", &sheets.ValueRange{Values: [][]interface{}{{"=1+1"}}}, 501},
		{"missing input option", prefix + "A1", "", &sheets.ValueRange{Values: [][]interface{}{{"bad"}}}, 400},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := api.Spreadsheets.Values.Update(id, test.rangeName, test.body).ValueInputOption(test.option).Do()
			wantErrorCode(t, err, test.code)
		})
	}
	read, err = api.Spreadsheets.Values.Get(id, prefix+"A1:C3").ValueRenderOption("UNFORMATTED_VALUE").Do()
	if err != nil || read.Values[0][2] != "Boss" || read.Values[1][1] != "keep" {
		t.Fatalf("rejected updates changed data: %#v %v", read, err)
	}
	grid, err := api.Spreadsheets.Get(id).IncludeGridData(true).Do()
	if err != nil || len(grid.Sheets[0].Data) == 0 || grid.Sheets[0].Data[0].RowData[1].Values[2].EffectiveValue.BoolValue == nil || !*grid.Sheets[0].Data[0].RowData[1].Values[2].EffectiveValue.BoolValue {
		t.Fatalf("grid data: %#v %v", grid, err)
	}
	cleared, err := api.Spreadsheets.Values.Clear(id, prefix+"A:D", &sheets.ClearValuesRequest{}).Do()
	if err != nil || cleared.ClearedRange != prefix+"A1:D8" {
		t.Fatalf("bounded clear: %#v %v", cleared, err)
	}
	read, err = api.Spreadsheets.Values.Get(id, prefix+"A1:D8").Do()
	if err != nil || len(read.Values) != 0 {
		t.Fatalf("empty readback: %#v %v", read, err)
	}
}

func TestOfficialSheetsChartValidationAndAtomicBatch(t *testing.T) {
	api, done := sheetsClient(t)
	defer done()
	created, err := api.Spreadsheets.Create(&sheets.Spreadsheet{}).Do()
	if err != nil {
		t.Fatal(err)
	}
	id := created.SpreadsheetId
	if _, err := api.Spreadsheets.Values.Update(id, "Sheet1!A1:C3", &sheets.ValueRange{Values: [][]interface{}{{"Name", "Manager", "Role"}, {"Ada", "", "CEO"}, {"Lee", "Ada", "Engineer"}}}).ValueInputOption("RAW").Do(); err != nil {
		t.Fatal(err)
	}
	chart := func(chartID int64) *sheets.Request {
		return &sheets.Request{AddChart: &sheets.AddChartRequest{Chart: &sheets.EmbeddedChart{ChartId: chartID, Spec: &sheets.ChartSpec{Title: "Organization", OrgChart: &sheets.OrgChartSpec{NodeSize: "MEDIUM", Labels: chartSource(0, 0), ParentLabels: chartSource(0, 1), Tooltips: chartSource(0, 2)}}, Position: &sheets.EmbeddedObjectPosition{NewSheet: true}}}}
	}
	_, err = api.Spreadsheets.BatchUpdate(id, &sheets.BatchUpdateSpreadsheetRequest{Requests: []*sheets.Request{chart(42), chart(42)}}).Do()
	wantErrorCode(t, err, 400)
	read, err := api.Spreadsheets.Get(id).Do()
	if err != nil || len(read.Sheets) != 1 {
		t.Fatalf("batch rollback: %#v %v", read, err)
	}
	_, err = api.Spreadsheets.BatchUpdate(id, &sheets.BatchUpdateSpreadsheetRequest{Requests: []*sheets.Request{chart(42), {DeleteSheet: &sheets.DeleteSheetRequest{SheetId: 0}}}}).Do()
	wantErrorCode(t, err, 501)
	read, err = api.Spreadsheets.Get(id).Do()
	if err != nil || len(read.Sheets) != 1 {
		t.Fatalf("unsupported batch rollback: %#v %v", read, err)
	}
	result, err := api.Spreadsheets.BatchUpdate(id, &sheets.BatchUpdateSpreadsheetRequest{Requests: []*sheets.Request{chart(42)}, IncludeSpreadsheetInResponse: true, ResponseIncludeGridData: true}).Do()
	if err != nil || result.Replies[0].AddChart.Chart.ChartId != 42 || result.UpdatedSpreadsheet == nil || len(result.UpdatedSpreadsheet.Sheets) != 2 || result.UpdatedSpreadsheet.Sheets[1].Properties.SheetType != "OBJECT" {
		t.Fatalf("chart response: %#v %v", result, err)
	}
	_, err = api.Spreadsheets.BatchUpdate(id, &sheets.BatchUpdateSpreadsheetRequest{Requests: []*sheets.Request{chart(42)}}).Do()
	wantErrorCode(t, err, 400)
	invalid := chart(43)
	invalid.AddChart.Chart.Spec.OrgChart.Labels = chartSource(999, 0)
	_, err = api.Spreadsheets.BatchUpdate(id, &sheets.BatchUpdateSpreadsheetRequest{Requests: []*sheets.Request{invalid}}).Do()
	wantErrorCode(t, err, 400)
	if _, err := api.Spreadsheets.BatchUpdate(id, &sheets.BatchUpdateSpreadsheetRequest{}).Do(); err != nil {
		t.Fatalf("empty batch: %v", err)
	}
	if _, err := api.Spreadsheets.Values.Update(id, "Sheet1!A3", &sheets.ValueRange{Values: [][]interface{}{{"Ada"}}}).ValueInputOption("RAW").Do(); err != nil {
		t.Fatal(err)
	}
	_, err = api.Spreadsheets.BatchUpdate(id, &sheets.BatchUpdateSpreadsheetRequest{Requests: []*sheets.Request{chart(43)}}).Do()
	wantErrorCode(t, err, 400)
	read, err = api.Spreadsheets.Get(id).Do()
	if err != nil || len(read.Sheets) != 2 {
		t.Fatalf("invalid chart changed state: %#v %v", read, err)
	}
}
