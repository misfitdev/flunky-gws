package server_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/misfitdev/floci-gws/internal/server"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
	"google.golang.org/api/sheets/v4"
)

func TestOfficialSheetsCreateReservesExplicitSheetIDs(t *testing.T) {
	api, done := sheetsClient(t)
	defer done()
	created, err := api.Spreadsheets.Create(&sheets.Spreadsheet{Sheets: []*sheets.Sheet{
		{Properties: &sheets.SheetProperties{Title: "Auto"}},
		{Properties: &sheets.SheetProperties{Title: "Explicit", ForceSendFields: []string{"SheetId"}}},
		{Properties: &sheets.SheetProperties{Title: "Second auto"}},
	}}).Do()
	if err != nil {
		t.Fatal(err)
	}
	got, err := api.Spreadsheets.Get(created.SpreadsheetId).Do()
	if err != nil || len(got.Sheets) != 3 {
		t.Fatalf("readback: %#v (%v)", got, err)
	}
	ids := map[int64]bool{}
	for i, title := range []string{"Auto", "Explicit", "Second auto"} {
		props := got.Sheets[i].Properties
		if props.Title != title || ids[props.SheetId] || (props.SheetId == 0) != (i == 1) {
			t.Fatalf("unexpected sheet %d: %+v", i, props)
		}
		ids[props.SheetId] = true
	}
}

func TestOfficialSheetsBatchResponseRangesValidation(t *testing.T) {
	api, done := sheetsClient(t)
	defer done()
	created, err := api.Spreadsheets.Create(&sheets.Spreadsheet{}).Do()
	if err != nil {
		t.Fatal(err)
	}
	result, err := api.Spreadsheets.BatchUpdate(created.SpreadsheetId, &sheets.BatchUpdateSpreadsheetRequest{
		IncludeSpreadsheetInResponse: true, ResponseRanges: []string{}, ForceSendFields: []string{"ResponseRanges"},
	}).Do()
	if err != nil || result.UpdatedSpreadsheet == nil || result.UpdatedSpreadsheet.SpreadsheetId != created.SpreadsheetId {
		t.Fatalf("empty response ranges: %#v (%v)", result, err)
	}
	_, err = api.Spreadsheets.BatchUpdate(created.SpreadsheetId, &sheets.BatchUpdateSpreadsheetRequest{
		IncludeSpreadsheetInResponse: true, ResponseRanges: []string{"Sheet1!A1"},
	}).Do()
	wantErrorCode(t, err, http.StatusNotImplemented)
}

func TestOfficialSheetsSparseGridReadbackPreservesRowPositions(t *testing.T) {
	api, done := sheetsClient(t)
	defer done()
	created, err := api.Spreadsheets.Create(&sheets.Spreadsheet{}).Do()
	if err != nil {
		t.Fatal(err)
	}
	_, err = api.Spreadsheets.Values.Update(created.SpreadsheetId, "Sheet1!B1000",
		&sheets.ValueRange{Values: [][]any{{"last"}}}).ValueInputOption("RAW").Do()
	if err != nil {
		t.Fatal(err)
	}
	got, err := api.Spreadsheets.Get(created.SpreadsheetId).IncludeGridData(true).Do()
	if err != nil || len(got.Sheets[0].Data) != 1 {
		t.Fatalf("grid readback: %#v (%v)", got, err)
	}
	grid := got.Sheets[0].Data[0]
	if grid.StartRow != 0 || grid.StartColumn != 0 || len(grid.RowData) != 1000 ||
		len(grid.RowData[998].Values) != 0 || grid.RowData[999].Values[1].EffectiveValue.StringValue == nil ||
		*grid.RowData[999].Values[1].EffectiveValue.StringValue != "last" {
		t.Fatal("sparse grid response changed row or column positions")
	}
}

func TestSheetsMalformedChartRequests(t *testing.T) {
	srv := httptest.NewServer(server.Handler())
	defer srv.Close()
	api, err := sheets.NewService(t.Context(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	created, err := api.Spreadsheets.Create(&sheets.Spreadsheet{}).Do()
	if err != nil {
		t.Fatal(err)
	}
	const labels = `"labels":{"sourceRange":{"sources":[{"endRowIndex":1,"endColumnIndex":1}]}}`
	for _, test := range []struct {
		name, body string
		code       int
	}{
		{"misspelled spec", `"spec":{"orgChrt":{}},"position":{"newSheet":true}`, 400},
		{"non-object orgChart", `"spec":{"orgChart":[]},"position":{"newSheet":true}`, 400},
		{"unsupported type", `"spec":{"pieChart":{}},"position":{"newSheet":true}`, 501},
		{"misspelled node size", `"spec":{"orgChart":{"nodeSzie":"SMALL",` + labels + `}},"position":{"newSheet":true}`, 400},
		{"unsupported node color", `"spec":{"orgChart":{"nodeColorStyle":{},` + labels + `}},"position":{"newSheet":true}`, 501},
		{"malformed source", `"spec":{"orgChart":{"labels":{"sourceRange":[]}}},"position":{"newSheet":true}`, 400},
		{"misspelled position", `"spec":{"orgChart":{` + labels + `}},"position":{"newSheeet":true}`, 400},
		{"unsupported position", `"spec":{"orgChart":{` + labels + `}},"position":{"sheetId":0}`, 501},
	} {
		t.Run(test.name, func(t *testing.T) {
			body := `{"requests":[{"addChart":{"chart":{` + test.body + `}}}]}`
			res, err := srv.Client().Post(srv.URL+"/v4/spreadsheets/"+created.SpreadsheetId+":batchUpdate",
				"application/json", strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			if res.StatusCode != test.code {
				t.Fatalf("status %d, want %d", res.StatusCode, test.code)
			}
		})
	}
	for _, ranges := range []string{`"Sheet1!A1"`, `[5]`} {
		res, err := srv.Client().Post(srv.URL+"/v4/spreadsheets/"+created.SpreadsheetId+":batchUpdate",
			"application/json", strings.NewReader(`{"responseRanges":`+ranges+`}`))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusBadRequest {
			t.Errorf("responseRanges %s returned %d", ranges, res.StatusCode)
		}
	}
	got, err := api.Spreadsheets.Get(created.SpreadsheetId).Do()
	if err != nil || len(got.Sheets) != 1 {
		t.Fatalf("rejected charts changed state: %#v (%v)", got, err)
	}
}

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

func TestOfficialSheetsHorizontalOrgChart(t *testing.T) {
	api, done := sheetsClient(t)
	defer done()
	created, err := api.Spreadsheets.Create(&sheets.Spreadsheet{}).Do()
	if err != nil {
		t.Fatal(err)
	}
	id := created.SpreadsheetId
	values := &sheets.ValueRange{Values: [][]any{
		{"Ada", nil, "Lee", "Ada"},
		{"", nil, "Ada"},
		{"CEO", nil, "Engineer"},
	}}
	if _, err := api.Spreadsheets.Values.Update(id, "Sheet1!A1:D3", values).ValueInputOption("RAW").Do(); err != nil {
		t.Fatal(err)
	}
	source := func(ranges ...*sheets.GridRange) *sheets.ChartData {
		return &sheets.ChartData{SourceRange: &sheets.ChartSourceRange{Sources: ranges}}
	}
	row := func(index, endColumn int64) *sheets.GridRange {
		return &sheets.GridRange{StartRowIndex: index, EndRowIndex: index + 1, EndColumnIndex: endColumn}
	}
	splitRow := func(index int64) *sheets.ChartData {
		second := row(index, 3)
		second.StartColumnIndex = 1
		return source(row(index, 1), second)
	}
	labels, parents, tooltips := splitRow(0), splitRow(1), splitRow(2)
	addChart := func(labelData *sheets.ChartData) *sheets.Request {
		return &sheets.Request{AddChart: &sheets.AddChartRequest{Chart: &sheets.EmbeddedChart{
			Spec: &sheets.ChartSpec{OrgChart: &sheets.OrgChartSpec{
				Labels: labelData, ParentLabels: parents, Tooltips: tooltips,
			}},
			Position: &sheets.EmbeddedObjectPosition{NewSheet: true},
		}}}
	}
	if _, err := api.Spreadsheets.BatchUpdate(id, &sheets.BatchUpdateSpreadsheetRequest{
		Requests: []*sheets.Request{addChart(labels)},
	}).Do(); err != nil {
		t.Fatalf("add horizontal chart: %v", err)
	}
	read, err := api.Spreadsheets.Get(id).Do()
	if err != nil || len(read.Sheets) != 2 || len(read.Sheets[1].Charts) != 1 {
		t.Fatalf("read horizontal chart: %#v %v", read, err)
	}
	chart := read.Sheets[1].Charts[0].Spec.OrgChart
	if chart == nil || !reflect.DeepEqual(chart.Labels, labels) ||
		!reflect.DeepEqual(chart.ParentLabels, parents) || !reflect.DeepEqual(chart.Tooltips, tooltips) {
		t.Fatalf("unexpected chart sources: %+v", chart)
	}

	for _, test := range []struct {
		name   string
		labels *sheets.ChartData
	}{
		{"duplicate in later column", source(row(0, 4))},
		{"rectangle", source(&sheets.GridRange{EndRowIndex: 2, EndColumnIndex: 3})},
		{"mixed orientations", source(row(0, 3), &sheets.GridRange{StartRowIndex: 1, EndRowIndex: 3, EndColumnIndex: 1})},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := api.Spreadsheets.BatchUpdate(id, &sheets.BatchUpdateSpreadsheetRequest{
				Requests: []*sheets.Request{addChart(labels), addChart(test.labels)},
			}).Do()
			wantErrorCode(t, err, 400)
			read, err := api.Spreadsheets.Get(id).Do()
			if err != nil || len(read.Sheets) != 2 {
				t.Fatalf("rejected batch changed state: %#v %v", read, err)
			}
		})
	}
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

func TestSheetsRejectsNonJSONResponseFormats(t *testing.T) {
	srv := httptest.NewServer(server.Handler())
	defer srv.Close()
	api, err := sheets.NewService(t.Context(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	created, err := api.Spreadsheets.Create(&sheets.Spreadsheet{}).Do()
	if err != nil {
		t.Fatal(err)
	}
	spreadsheet := srv.URL + "/v4/spreadsheets/" + created.SpreadsheetId
	for _, test := range []struct {
		method, target string
		code           int
	}{
		{http.MethodGet, spreadsheet + "?alt=proto", http.StatusNotImplemented},
		{http.MethodGet, spreadsheet + "?alt=xml", http.StatusBadRequest},
		{http.MethodPut, spreadsheet + "/values/Sheet1!A1?valueInputOption=RAW&alt=media", http.StatusNotImplemented},
	} {
		req, err := http.NewRequest(test.method, test.target, strings.NewReader(`{"values":[["written"]]}`))
		if err != nil {
			t.Fatal(err)
		}
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != test.code {
			t.Errorf("%s %s returned %d, want %d", test.method, test.target, res.StatusCode, test.code)
		}
	}
	read, err := api.Spreadsheets.Values.Get(created.SpreadsheetId, "Sheet1!A1").Do()
	if err != nil || len(read.Values) != 0 {
		t.Fatalf("rejected response format changed state: %#v (%v)", read, err)
	}
}

func TestOfficialSheetsValuesUpdateBodyRangeMustMatchURL(t *testing.T) {
	srv := httptest.NewServer(server.Handler())
	defer srv.Close()
	api, err := sheets.NewService(t.Context(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	created, err := api.Spreadsheets.Create(&sheets.Spreadsheet{}).Do()
	if err != nil {
		t.Fatal(err)
	}
	id := created.SpreadsheetId
	_, err = api.Spreadsheets.Values.Update(id, "Sheet1!A1", &sheets.ValueRange{Range: "Sheet1!B5", Values: [][]any{{"x"}}}).ValueInputOption("RAW").Do()
	var apiErr *googleapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != http.StatusNotImplemented {
		t.Fatalf("mismatched body range error = %v", err)
	}
	read, err := api.Spreadsheets.Values.Get(id, "Sheet1!A1:B5").Do()
	if err != nil || len(read.Values) != 0 {
		t.Fatalf("mismatched body range wrote cells: %#v (%v)", read, err)
	}
	if _, err := api.Spreadsheets.Values.Update(id, "Sheet1!A1", &sheets.ValueRange{Range: "Sheet1!A1", Values: [][]any{{"y"}}}).ValueInputOption("RAW").Do(); err != nil {
		t.Fatalf("matching body range: %v", err)
	}
	// A1 expands from its anchor while A1:A1 bounds the write to one cell.
	_, err = api.Spreadsheets.Values.Update(id, "Sheet1!A1", &sheets.ValueRange{Range: "Sheet1!A1:A1", Values: [][]any{{"y", "spill"}}}).ValueInputOption("RAW").Do()
	if !errors.As(err, &apiErr) || apiErr.Code != http.StatusNotImplemented {
		t.Fatalf("anchor URL with bounded body range = %v", err)
	}
	_, err = api.Spreadsheets.Values.Update(id, "Sheet1!A1", &sheets.ValueRange{Range: "Sheet1!R1C1", Values: [][]any{{"z"}}}).ValueInputOption("RAW").Do()
	if !errors.As(err, &apiErr) || apiErr.Code != http.StatusNotImplemented || !strings.Contains(apiErr.Message, "R1C1") {
		t.Fatalf("R1C1 body range = %v", err)
	}
	_, err = api.Spreadsheets.Values.Update(id, "Sheet1!A1", &sheets.ValueRange{Range: "not a range!!", Values: [][]any{{"z"}}}).ValueInputOption("RAW").Do()
	if !errors.As(err, &apiErr) || apiErr.Code != http.StatusBadRequest {
		t.Fatalf("invalid body range error = %v", err)
	}
	read, err = api.Spreadsheets.Values.Get(id, "Sheet1!A1").Do()
	if err != nil || len(read.Values) != 1 || read.Values[0][0] != "y" {
		t.Fatalf("readback: %#v (%v)", read, err)
	}
}

func TestOfficialSheetsGridReadbackLimit(t *testing.T) {
	// Without memory rollback, only commit ordering keeps a refused batch
	// from being applied.
	handler, closeStore, err := server.OpenWithAuth(t.Context(), "example.test", "", server.OIDCConfig{}, nil, server.WithoutMemoryRollback())
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore()
	srv := httptest.NewServer(handler)
	defer srv.Close()
	api, err := sheets.NewService(t.Context(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	created, err := api.Spreadsheets.Create(&sheets.Spreadsheet{Sheets: []*sheets.Sheet{{Properties: &sheets.SheetProperties{
		Title: "Tall", GridProperties: &sheets.GridProperties{RowCount: 2_000_000, ColumnCount: 1},
	}}}}).Do()
	if err != nil {
		t.Fatal(err)
	}
	id := created.SpreadsheetId
	write := func(cell string) {
		t.Helper()
		if _, err := api.Spreadsheets.Values.Update(id, "Tall!"+cell, &sheets.ValueRange{Values: [][]any{{"x"}}}).ValueInputOption("RAW").Do(); err != nil {
			t.Fatal(err)
		}
	}
	// The budget counts one position per row plus one per stored cell.
	write("A999999")
	if got, err := api.Spreadsheets.Get(id).IncludeGridData(true).Do(); err != nil || len(got.Sheets[0].Data[0].RowData) != 999_999 {
		t.Fatalf("grid readback at the limit: %v", err)
	}
	write("A1000001")
	_, err = api.Spreadsheets.Get(id).IncludeGridData(true).Do()
	var apiErr *googleapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != http.StatusNotImplemented {
		t.Fatalf("grid readback over the limit: %v", err)
	}
	if got, err := api.Spreadsheets.Values.Get(id, "Tall!A1000001").Do(); err != nil || got.Values[0][0] != "x" {
		t.Fatalf("values readback still works: %#v (%v)", got, err)
	}
	// A mask that excludes grid data does not need it built.
	if got, err := api.Spreadsheets.Get(id).IncludeGridData(true).Fields("spreadsheetId").Do(); err != nil || got.SpreadsheetId != id {
		t.Fatalf("grid-free field mask over the limit: %#v (%v)", got, err)
	}
	// Clearing the distant value brings readback back under the limit.
	if _, err := api.Spreadsheets.Values.Clear(id, "Tall!A1000001", &sheets.ClearValuesRequest{}).Do(); err != nil {
		t.Fatal(err)
	}
	if got, err := api.Spreadsheets.Get(id).IncludeGridData(true).Do(); err != nil || len(got.Sheets[0].Data[0].RowData) != 999_999 {
		t.Fatalf("grid readback after clearing the distant value: %v", err)
	}
	write("A1000001")

	// A refused response must not leave the batch applied.
	tallID := created.Sheets[0].Properties.SheetId
	write("A1")
	addChart := &sheets.Request{AddChart: &sheets.AddChartRequest{Chart: &sheets.EmbeddedChart{
		Spec: &sheets.ChartSpec{OrgChart: &sheets.OrgChartSpec{Labels: &sheets.ChartData{SourceRange: &sheets.ChartSourceRange{
			Sources: []*sheets.GridRange{{SheetId: tallID, StartRowIndex: 0, EndRowIndex: 1, StartColumnIndex: 0, EndColumnIndex: 1}},
		}}}},
		Position: &sheets.EmbeddedObjectPosition{NewSheet: true},
	}}}
	if _, err := api.Spreadsheets.BatchUpdate(id, &sheets.BatchUpdateSpreadsheetRequest{Requests: []*sheets.Request{addChart}}).Do(); err != nil {
		t.Fatalf("control batch without grid response: %v", err)
	}
	_, err = api.Spreadsheets.BatchUpdate(id, &sheets.BatchUpdateSpreadsheetRequest{
		Requests: []*sheets.Request{addChart}, IncludeSpreadsheetInResponse: true, ResponseIncludeGridData: true,
	}).Do()
	if !errors.As(err, &apiErr) || apiErr.Code != http.StatusNotImplemented {
		t.Fatalf("batch with oversized grid response: %v", err)
	}
	got, err := api.Spreadsheets.Get(id).Do()
	if err != nil || len(got.Sheets) != 2 {
		t.Fatalf("refused batch changed the spreadsheet: %v sheets (%v)", got, err)
	}
	// A response mask that excludes grid data lets the same batch succeed.
	masked, err := api.Spreadsheets.BatchUpdate(id, &sheets.BatchUpdateSpreadsheetRequest{
		Requests: []*sheets.Request{addChart}, IncludeSpreadsheetInResponse: true, ResponseIncludeGridData: true,
	}).Fields("replies").Do()
	if err != nil || len(masked.Replies) != 1 {
		t.Fatalf("batch with grid-free response mask: %#v (%v)", masked, err)
	}
}

func TestOfficialSheetsGridReadbackLimitCountsWideRows(t *testing.T) {
	srv := httptest.NewServer(server.Handler())
	defer srv.Close()
	api, err := sheets.NewService(t.Context(), option.WithEndpoint(srv.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	created, err := api.Spreadsheets.Create(&sheets.Spreadsheet{Sheets: []*sheets.Sheet{{Properties: &sheets.SheetProperties{
		Title: "Wide", GridProperties: &sheets.GridProperties{RowCount: 60, ColumnCount: 18278},
	}}}}).Do()
	if err != nil {
		t.Fatal(err)
	}
	// One value at the right edge of each row stores every cell position to
	// its left: 55 rows of 18,278 positions exceed the budget.
	for row := 1; row <= 55; row++ {
		if _, err := api.Spreadsheets.Values.Update(created.SpreadsheetId, fmt.Sprintf("Wide!ZZZ%d", row), &sheets.ValueRange{Values: [][]any{{"x"}}}).ValueInputOption("RAW").Do(); err != nil {
			t.Fatal(err)
		}
	}
	_, err = api.Spreadsheets.Get(created.SpreadsheetId).IncludeGridData(true).Do()
	var apiErr *googleapi.Error
	if !errors.As(err, &apiErr) || apiErr.Code != http.StatusNotImplemented {
		t.Fatalf("wide grid readback over the limit: %v", err)
	}
	// Clearing the distant column while column A keeps values shrinks each row.
	if _, err := api.Spreadsheets.Values.Update(created.SpreadsheetId, "Wide!A1:A55", &sheets.ValueRange{Values: func() [][]any {
		rows := make([][]any, 55)
		for i := range rows {
			rows[i] = []any{"a"}
		}
		return rows
	}()}).ValueInputOption("RAW").Do(); err != nil {
		t.Fatal(err)
	}
	if _, err := api.Spreadsheets.Values.Clear(created.SpreadsheetId, "Wide!ZZZ1:ZZZ55", &sheets.ClearValuesRequest{}).Do(); err != nil {
		t.Fatal(err)
	}
	got, err := api.Spreadsheets.Get(created.SpreadsheetId).IncludeGridData(true).Do()
	if err != nil || len(got.Sheets) != 1 || len(got.Sheets[0].Data) != 1 || len(got.Sheets[0].Data[0].RowData) != 55 {
		t.Fatalf("grid readback after clearing the distant column: %#v (%v)", got, err)
	}
	for row, data := range got.Sheets[0].Data[0].RowData {
		if len(data.Values) != 1 {
			t.Fatalf("row %d keeps %d cells after clearing, want 1", row+1, len(data.Values))
		}
	}
}
