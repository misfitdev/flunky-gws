package directory

import (
	"bytes"
	"net/http"
)

// respondLocked encodes a stable response under the state mutex without
// sharing mutable state with the network writer. SQLite and enforcing mode
// already buffer the response until their request transaction has finished.
func (d *Directory) respondLocked(w http.ResponseWriter, r *http.Request, respond http.HandlerFunc) {
	buffer, buffered := w.(*responseBuffer)
	if !buffered {
		buffer = &responseBuffer{}
	}
	func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		respond(buffer, r)
	}()
	if !buffered {
		buffer.flush(w)
	}
}

type responseBuffer struct {
	headers http.Header
	body    bytes.Buffer
	status  int
}

func (b *responseBuffer) Header() http.Header {
	if b.headers == nil {
		b.headers = make(http.Header)
	}
	return b.headers
}

func (b *responseBuffer) WriteHeader(status int) {
	if b.status == 0 {
		b.status = status
	}
}

func (b *responseBuffer) Write(p []byte) (int, error) {
	if b.status == 0 {
		b.status = http.StatusOK
	}
	return b.body.Write(p)
}

func (b *responseBuffer) flush(w http.ResponseWriter) {
	for k, values := range b.headers {
		w.Header()[k] = values
	}
	if b.status == 0 {
		b.status = http.StatusOK
	}
	w.WriteHeader(b.status)
	if b.body.Len() != 0 {
		_, _ = w.Write(b.body.Bytes())
	}
}
