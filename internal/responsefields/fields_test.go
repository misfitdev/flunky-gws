package responsefields

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestProjectionPreservesIntegerAndWildcardFields(t *testing.T) {
	h := Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"sheets":[{"properties":{"title":"Data","sheetId":0},"data":[{"rowData":[{"values":[{"formattedValue":"cell"}]}]}]}],"spreadsheetId":"test"}`)
	}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v4/spreadsheets/test?fields=*,sheets(properties(title))", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"sheetId":0`) ||
		!strings.Contains(w.Body.String(), `"formattedValue":"cell"`) {
		t.Fatalf("wildcard projection lost a field: HTTP %d: %s", w.Code, w.Body)
	}

	h = Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"sheets":[{"properties":{"sheetId":9007199254740993}}]}`)
	}))
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v4/spreadsheets/test?fields=sheets(properties(sheetId))", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"sheetId":9007199254740993`) {
		t.Fatalf("projected number changed: HTTP %d: %s", w.Code, w.Body)
	}
}

func TestInvalidFieldsQueryDoesNotReachHandler(t *testing.T) {
	h := Wrap(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("invalid selector reached mutation handler")
	}))
	for _, query := range []string{"fields=%zz", "fields=id&fields=email", "fields=*,*/noSuchField"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/admin/directory/v1/groups?"+query, nil))
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s returned HTTP %d", query, w.Code)
		}
	}
}

func TestWildcardDescendantsAndUnrelatedQueryEncoding(t *testing.T) {
	h := Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"sheets":[{"properties":{"title":"Data","sheetId":0}}]}`)
	}))
	for _, test := range []struct{ query, body string }{
		{"unrelated=%zz", `{"sheets":[{"properties":{"title":"Data","sheetId":0}}]}`},
		{"unrelated=%zz&fields=sheets/*/title", `{"sheets":[{"properties":{"title":"Data"}}]}`},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v4/spreadsheets/test?"+test.query, nil))
		if w.Code != http.StatusOK || w.Body.String() != test.body {
			t.Errorf("%s returned HTTP %d: %s", test.query, w.Code, w.Body)
		}
	}
}

func FuzzFieldSelectors(f *testing.F) {
	for _, mask := range []string{"id,email", "groups(id,email),nextPageToken", "sheets/properties(title,sheetId)", "*", "id,", "id,id(unknown)", "groups(", "a/b/c"} {
		f.Add(mask)
	}
	loadOnce.Do(load)
	f.Fuzz(func(t *testing.T, mask string) {
		if len(mask) > 4096 {
			t.Skip()
		}
		p := parser{text: mask}
		selection, err := p.list(false)
		if err != nil {
			return
		}
		if err := validate(selection, contractData.Schemas["sheets:Spreadsheet"]); err != nil {
			return
		}
		_ = project(map[string]any{"spreadsheetId": "id", "sheets": []any{map[string]any{"properties": map[string]any{"title": "Data", "sheetId": float64(0)}}}}, selection)
	})
}

func TestSelectsMatchesProjectionWildcardUnion(t *testing.T) {
	for _, tc := range []struct {
		mask string
		want bool
	}{
		{"", true},
		{"spreadsheetId", false},
		{"sheets(properties)", false},
		{"sheets(data)", true},
		{"*,sheets(properties)", true},
		{"sheets(*)", true},
	} {
		r := httptest.NewRequest(http.MethodGet, "/v4/spreadsheets/1?fields="+url.QueryEscape(tc.mask), nil)
		if got := Selects(r, "sheets", "data"); got != tc.want {
			t.Errorf("Selects(%q) = %v, want %v", tc.mask, got, tc.want)
		}
	}
}
