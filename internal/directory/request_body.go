package directory

import (
	"bytes"
	"io"
	"net/http"
)

const (
	maxWorkspaceBody = 4 << 20
	maxStateBody     = 8 << 20
)

// BufferRequestBody bounds network reads before Workspace takes either lock.
// Route handlers still own decoding, authorization and error precedence.
func BufferRequestBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if buffersRequestBody(r) {
			r = bufferRequestBody(r)
		}
		next.ServeHTTP(w, r)
	})
}

func buffersRequestBody(r *http.Request) bool {
	return r.Body != nil && r.Body != http.NoBody &&
		(r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch)
}

func bufferRequestBody(r *http.Request) *http.Request {
	limit := int64(maxWorkspaceBody)
	if r.URL.Path == "/_floci/state" {
		limit = maxStateBody
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	var reader io.Reader = bytes.NewReader(raw)
	if err != nil {
		reader = io.MultiReader(reader, requestReadError{err})
	}
	// Leave closure of the original request body to net/http.
	buffered := r.WithContext(r.Context())
	buffered.Body = io.NopCloser(reader)
	return buffered
}

type requestReadError struct{ err error }

func (e requestReadError) Read([]byte) (int, error) {
	return 0, e.err
}
