package server

import (
	"net/http"

	"github.com/misfitdev/floci-gws/internal/directory"
)

// Handler creates an isolated in-memory Workspace API server.
func Handler() http.Handler {
	return handler(directory.New())
}

func HandlerForOrganization(domain string) (http.Handler, error) {
	store, err := directory.NewForDomain(domain)
	if err != nil {
		return nil, err
	}
	return handler(store), nil
}

func handler(store *directory.Directory) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.Handle("/admin/directory/v1/", store)
	mux.HandleFunc("/admin/directory_v1/channels/stop", store.ServeDirectoryChannelsStopHTTP)
	mux.HandleFunc("/admin/reports/v1/", store.ServeReportsHTTP)
	mux.HandleFunc("/admin/reports_v1/channels/stop", store.ServeReportsHTTP)
	mux.HandleFunc("/admin/datatransfer/v1/", store.ServeDataTransferHTTP)
	mux.HandleFunc("/_floci/fixtures/", store.ServeFixturesHTTP)
	mux.HandleFunc("/groups/v1/groups/", store.ServeSettingsHTTP)
	return mux
}
