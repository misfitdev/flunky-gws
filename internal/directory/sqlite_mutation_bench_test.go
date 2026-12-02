package directory

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func BenchmarkSQLiteGroupMutation(b *testing.B) {
	for _, size := range []int{100, 1000} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			memory, err := NewForDomain("example.test")
			if err != nil {
				b.Fatal(err)
			}
			call := func(handler http.Handler, method, path, body string) {
				b.Helper()
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, httptest.NewRequest(method, path, strings.NewReader(body)))
				if response.Code >= 300 {
					b.Fatalf("%s %s: %d %s", method, path, response.Code, response.Body)
				}
			}
			const groups = "/admin/directory/v1/groups"
			for i := range size {
				call(memory, http.MethodPost, groups, fmt.Sprintf(`{"email":"group-%d@example.test","name":"Fixture %d"}`, i, i))
			}
			state, err := memory.encodeState()
			if err != nil {
				b.Fatal(err)
			}
			store, err := OpenForDomain("example.test", filepath.Join(b.TempDir(), "workspace.db"))
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() {
				if err := store.Close(); err != nil {
					b.Error(err)
				}
			})
			seed := httptest.NewRecorder()
			store.PersistedHTTP(http.HandlerFunc(store.ServeStateFixturesHTTP)).ServeHTTP(seed,
				httptest.NewRequest(http.MethodPost, "/_floci/state", bytes.NewReader(state)))
			if seed.Code != http.StatusOK {
				b.Fatalf("seed: %d %s", seed.Code, seed.Body)
			}
			changes := func() int64 {
				b.Helper()
				var value int64
				if err := store.db.QueryRow("SELECT total_changes()").Scan(&value); err != nil {
					b.Fatal(err)
				}
				return value
			}
			handler := store.PersistedHTTP(store)
			before := changes()
			for i := 0; b.Loop(); i++ {
				call(handler, http.MethodPatch, groups+"/1", fmt.Sprintf(`{"name":"Changed %d"}`, i))
			}
			b.ReportMetric(float64(changes()-before)/float64(b.N), "sql-rows/op")
		})
	}
}
