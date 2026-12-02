package server

import (
	"context"
	"errors"
	"net/http"

	"github.com/misfitdev/floci-gws/internal/directory"
	"github.com/misfitdev/floci-gws/internal/dwd"
	"github.com/misfitdev/floci-gws/internal/oidc"
	"github.com/misfitdev/floci-gws/internal/responsefields"
)

// Handler creates an isolated in-memory Workspace API server.
func Handler() http.Handler {
	store := directory.New()
	return withHealth(directory.BufferRequestBody(store.PersistedHTTP(handler(store, false))))
}

type OIDCConfig struct {
	Issuer  string
	Clients []oidc.ClientRegistration
}

func HandlerForOrganization(domain string) (http.Handler, error) {
	result, _, err := Open(context.Background(), domain, "", OIDCConfig{})
	return result, err
}

func HandlerForOrganizationSQLite(domain, path string) (http.Handler, func() error, error) {
	if path == "" {
		return nil, nil, errors.New("database path is required")
	}
	return Open(context.Background(), domain, path, OIDCConfig{})
}

// Open configures the Workspace server and optional OIDC issuer for one organization.
// An empty database path selects in-memory storage.
func Open(ctx context.Context, domain, path string, config OIDCConfig) (http.Handler, func() error, error) {
	return OpenWithAuth(ctx, domain, path, config, nil)
}

// Option adjusts server behavior at startup.
type Option func(*directory.Directory)

// WithoutMemoryRollback disables the per-write state snapshot in memory mode.
func WithoutMemoryRollback() Option {
	return func(d *directory.Directory) { d.DisableMemoryRollback() }
}

func OpenWithAuth(ctx context.Context, domain, path string, config OIDCConfig, delegated *dwd.Config, options ...Option) (http.Handler, func() error, error) {
	var store *directory.Directory
	var err error
	if path == "" {
		store, err = directory.NewForDomain(domain)
	} else {
		store, err = directory.OpenForDomainContext(ctx, domain, path)
	}
	if err != nil {
		return nil, nil, err
	}
	for _, option := range options {
		option(store)
	}
	handler := handler(store, delegated != nil)
	var authority *dwd.Authority
	if delegated != nil {
		authority, err = dwd.New(ctx, store, *delegated)
		if err != nil {
			return nil, nil, errors.Join(err, store.Close())
		}
		handler = store.GuardedHTTP(handler, authority.Authorize)
	} else {
		handler = directory.BufferRequestBody(store.PersistedHTTP(handler))
	}
	if config.Issuer != "" {
		issuer, err := oidc.New(ctx, store, config.Issuer, config.Clients)
		if err != nil {
			return nil, nil, errors.Join(err, store.Close())
		}
		handler = issuer.Wrap(handler)
	} else if len(config.Clients) > 0 {
		return nil, nil, errors.Join(errors.New("OIDC client configuration requires an OIDC issuer"), store.Close())
	}
	if authority != nil {
		handler = authority.Wrap(handler, store.SerializedHTTP, config.Issuer != "")
	}
	return withHealth(handler), store.Close, nil
}

func withHealth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok\n"))
	})
}

func handler(store *directory.Directory, enforcing bool) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/admin/directory/v1/", store)
	mux.HandleFunc("/admin/directory_v1/channels/stop", store.ServeDirectoryChannelsStopHTTP)
	mux.HandleFunc("/admin/reports/v1/", store.ServeReportsHTTP)
	mux.HandleFunc("/admin/reports_v1/channels/stop", store.ServeReportsHTTP)
	mux.HandleFunc("/admin/datatransfer/v1/", store.ServeDataTransferHTTP)
	mux.HandleFunc("/_floci/fixtures/", store.ServeFixturesHTTP)
	if enforcing {
		mux.HandleFunc("POST /_floci/fixtures/dwd/admins", store.ServeDWDAdminFixture)
	}
	mux.HandleFunc("/_floci/state", store.ServeStateFixturesHTTP)
	mux.HandleFunc("/groups/v1/groups/", store.ServeSettingsHTTP)
	mux.HandleFunc("/v1/groups", store.ServeCloudIdentityHTTP)
	mux.HandleFunc("/v1/groups:lookup", store.ServeCloudIdentityHTTP)
	mux.HandleFunc("/v1/groups/", store.ServeCloudIdentityHTTP)
	mux.HandleFunc("/v4/spreadsheets", store.ServeSheetsHTTP)
	mux.HandleFunc("/v4/spreadsheets/", store.ServeSheetsHTTP)
	return responsefields.Wrap(mux)
}
