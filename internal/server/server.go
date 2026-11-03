package server

import (
	"net/http"

	"github.com/misfitdev/floci-gws/internal/directory"
	"github.com/misfitdev/floci-gws/internal/responsefields"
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

func HandlerForOrganizationSQLite(domain, path string) (http.Handler, func() error, error) {
	store, err := directory.OpenForDomain(domain, path)
	if err != nil {
		return nil, nil, err
	}
	return store.PersistedHTTP(handler(store)), store.Close, nil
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
	mux.HandleFunc("/_floci/state", store.ServeStateFixturesHTTP)
	mux.HandleFunc("/groups/v1/groups/", store.ServeSettingsHTTP)
	mux.HandleFunc("/v1/groups", store.ServeCloudIdentityHTTP)
	mux.HandleFunc("/v1/groups:lookup", store.ServeCloudIdentityHTTP)
	mux.HandleFunc("/v1/groups/", store.ServeCloudIdentityHTTP)
	mux.HandleFunc("/v4/spreadsheets", store.ServeSheetsHTTP)
	mux.HandleFunc("/v4/spreadsheets/", store.ServeSheetsHTTP)
	return responsefields.Wrap(mux)
}
