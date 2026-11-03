package responsefields

import "testing"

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
