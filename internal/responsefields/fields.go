// Package responsefields implements Google's fields partial-response parameter
// using response schemas extracted from official discovery documents.
package responsefields

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
)

//go:embed contracts.json
var rawContracts []byte

type schema struct {
	Ref    string             `json:"ref"`
	Fields map[string]*schema `json:"fields"`
	Items  *schema            `json:"items"`
	Map    *schema            `json:"map"`
}
type route struct {
	Method, Path, Schema string
	pattern              *regexp.Regexp
}
type contracts struct {
	Schemas map[string]*schema
	Routes  []route
}

var loadOnce sync.Once
var contractData contracts
var loadErr error

// KnownField reports whether a JSON field is declared by an official resource
// schema. It also lets narrow handlers distinguish unimplemented valid fields
// from malformed requests without inventing success for ignored input.
func KnownField(schemaName, field string) bool {
	loadOnce.Do(load)
	s := resolve(contractData.Schemas[schemaName])
	return s != nil && (s.Fields[field] != nil || s.Map != nil)
}

// Selects reports whether the request's fields mask can include the value at
// path. An absent or unparsable mask selects everything; Wrap rejects
// unparsable masks before the handler runs.
func Selects(r *http.Request, path ...string) bool {
	if selected, ok := r.Context().Value(selectionKey{}).(*selection); ok {
		return selected.includes(path)
	}
	// ParseQuery keeps well-formed pairs even when another pair is malformed.
	query, _ := url.ParseQuery(r.URL.RawQuery)
	if query.Get("fields") == "" {
		return true
	}
	p := parser{text: query.Get("fields")}
	selected, err := p.list(false)
	if err != nil {
		return true
	}
	return selected.includes(path)
}

type selectionKey struct{}

func (s *selection) includes(path []string) bool {
	for _, name := range path {
		if s.leaf {
			return true
		}
		// Match project, which unions the wildcard with the named branch.
		next := union(s.fields["*"], s.fields[name])
		if next == nil {
			return false
		}
		s = next
	}
	return true
}

// canonicalPath matches the Directory dispatcher, which trims trailing slashes
// and decodes each segment before routing. Re-escaping each decoded segment
// gives one spelling per route while an escaped slash stays inside its segment.
func canonicalPath(escapedPath string) (string, bool) {
	segments := strings.Split(strings.TrimRight(escapedPath, "/"), "/")
	for i, segment := range segments {
		decoded, err := url.PathUnescape(segment)
		if err != nil {
			return escapedPath, false
		}
		segments[i] = url.PathEscape(decoded)
	}
	return strings.Join(segments, "/"), true
}

// Documented reports whether an official discovery method with a response
// schema matches the escaped request path. Methods without a response body are
// not in the contracts and are never reported.
func Documented(method, escapedPath string) bool {
	loadOnce.Do(load)
	if loadErr != nil {
		return false
	}
	escapedPath, ok := canonicalPath(escapedPath)
	if !ok {
		return false
	}
	return matchRoute(method, escapedPath) != nil
}

func matchRoute(method, path string) *route {
	for i := range contractData.Routes {
		r := &contractData.Routes[i]
		if r.Method == method && r.pattern.MatchString(path) {
			return r
		}
	}
	return nil
}

func load() {
	loadErr = json.Unmarshal(rawContracts, &contractData)
	if loadErr != nil {
		return
	}
	placeholder := regexp.MustCompile(`\{[^}]+\}`)
	for i := range contractData.Routes {
		r := &contractData.Routes[i]
		matches := placeholder.FindAllStringIndex(r.Path, -1)
		var pattern strings.Builder
		pattern.WriteByte('^')
		at := 0
		for _, span := range matches {
			pattern.WriteString(regexp.QuoteMeta(r.Path[at:span[0]]))
			name := r.Path[span[0]:span[1]]
			if strings.Contains(name, "+") || strings.Contains(name, "orgUnitPath") {
				pattern.WriteString(`.+`)
			} else {
				pattern.WriteString(`[^/]+`)
			}
			at = span[1]
		}
		pattern.WriteString(regexp.QuoteMeta(r.Path[at:]))
		pattern.WriteByte('$')
		r.pattern, loadErr = regexp.Compile(pattern.String())
		if loadErr != nil {
			return
		}
	}
	sort.SliceStable(contractData.Routes, func(i, j int) bool { return len(contractData.Routes[i].Path) > len(contractData.Routes[j].Path) })
}

type selection struct {
	leaf   bool
	fields map[string]*selection
}
type parser struct {
	text string
	pos  int
}

func (p *parser) skip() {
	for p.pos < len(p.text) && p.text[p.pos] == ' ' {
		p.pos++
	}
}
func (p *parser) list(nested bool) (*selection, error) {
	result := &selection{fields: map[string]*selection{}}
	for {
		p.skip()
		current := result
		for {
			start := p.pos
			for p.pos < len(p.text) {
				ch := p.text[p.pos]
				if ch == '/' || ch == ',' || ch == '(' || ch == ')' || ch == ' ' {
					break
				}
				p.pos++
			}
			name := p.text[start:p.pos]
			if name == "" {
				return nil, fmt.Errorf("invalid fields selector")
			}
			child := current.fields[name]
			if child == nil {
				child = &selection{fields: map[string]*selection{}}
				current.fields[name] = child
			}
			current = child
			p.skip()
			if p.pos < len(p.text) && p.text[p.pos] == '/' {
				p.pos++
				continue
			}
			break
		}
		if p.pos < len(p.text) && p.text[p.pos] == '(' {
			p.pos++
			sub, err := p.list(true)
			if err != nil {
				return nil, err
			}
			merge(current, sub)
		} else {
			current.leaf = true
		}
		p.skip()
		if p.pos == len(p.text) {
			if nested {
				return nil, fmt.Errorf("unclosed fields selector")
			}
			return result, nil
		}
		switch p.text[p.pos] {
		case ',':
			p.pos++
		case ')':
			if !nested {
				return nil, fmt.Errorf("unexpected closing parenthesis")
			}
			p.pos++
			return result, nil
		default:
			return nil, fmt.Errorf("invalid fields separator")
		}
	}
}
func merge(dst, src *selection) {
	dst.leaf = dst.leaf || src.leaf
	for key, value := range src.fields {
		if existing := dst.fields[key]; existing != nil {
			merge(existing, value)
		} else {
			dst.fields[key] = value
		}
	}
}
func resolve(s *schema) *schema {
	for s != nil {
		if s.Ref != "" {
			s = contractData.Schemas[s.Ref]
			continue
		}
		if s.Items != nil {
			s = s.Items
			continue
		}
		break
	}
	return s
}

type validationKey struct {
	selection *selection
	schema    *schema
}

func validate(selected *selection, s *schema) error {
	return validateSelection(selected, s, make(map[validationKey]error))
}

func validateSelection(selected *selection, s *schema, checked map[validationKey]error) (err error) {
	if selected.leaf && len(selected.fields) == 0 {
		return nil
	}
	s = resolve(s)
	if s == nil {
		return fmt.Errorf("response schema unavailable")
	}
	key := validationKey{selected, s}
	if prior, ok := checked[key]; ok {
		return prior
	}
	// Wildcards can visit the same schema through different fields.
	defer func() { checked[key] = err }()
	for name, child := range selected.fields {
		if name == "*" {
			if len(child.fields) == 0 {
				continue
			}
			matches := s.Map != nil && validateSelection(child, s.Map, checked) == nil
			for _, field := range s.Fields {
				if !matches && validateSelection(child, field, checked) == nil {
					matches = true
					break
				}
			}
			if !matches {
				return fmt.Errorf("Invalid field selection %s", name)
			}
			continue
		}
		next := s.Fields[name]
		if next == nil {
			next = s.Map
		}
		if next == nil {
			return fmt.Errorf("Invalid field selection %s", name)
		}
		if err := validateSelection(child, next, checked); err != nil {
			return err
		}
	}
	return nil
}
func project(value any, selected *selection) any {
	if selected.leaf {
		return value
	}
	switch data := value.(type) {
	case []any:
		out := make([]any, len(data))
		for i, item := range data {
			out[i] = project(item, selected)
		}
		return out
	case map[string]any:
		out := map[string]any{}
		for name, item := range data {
			child := union(selected.fields["*"], selected.fields[name])
			if child != nil {
				out[name] = project(item, child)
			}
		}
		return out
	default:
		return value
	}
}

func union(a, b *selection) *selection {
	if a == nil {
		return b
	}
	if b == nil || a.leaf {
		return a
	}
	if b.leaf {
		return b
	}
	out := &selection{fields: make(map[string]*selection, len(a.fields)+len(b.fields))}
	for name, child := range a.fields {
		out.fields[name] = child
	}
	for name, child := range b.fields {
		out.fields[name] = union(out.fields[name], child)
	}
	return out
}

func fail(w http.ResponseWriter, code int, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": code, "message": message, "errors": []any{map[string]any{"domain": "global", "reason": "invalidParameter", "message": message, "location": "fields", "locationType": "parameter"}}}})
}

// Wrap validates selectors before a mutation, then projects successful JSON.
func Wrap(next http.Handler) http.Handler {
	loadOnce.Do(load)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var mask string
		fieldsSeen := false
		for pair := range strings.SplitSeq(r.URL.RawQuery, "&") {
			key, _, _ := strings.Cut(pair, "=")
			if key, err := url.QueryUnescape(key); err != nil || key != "fields" {
				continue
			}
			if fieldsSeen {
				fail(w, 400, "fields must occur once")
				return
			}
			query, err := url.ParseQuery(pair)
			if err != nil {
				fail(w, 400, "invalid fields query encoding")
				return
			}
			mask = query.Get("fields")
			fieldsSeen = true
		}
		if mask == "" {
			next.ServeHTTP(w, r)
			return
		}
		if loadErr != nil {
			fail(w, 500, "response field contracts unavailable")
			return
		}
		var responseSchema *schema
		path := r.URL.EscapedPath()
		if strings.HasPrefix(r.URL.Path, "/admin/directory/v1/") {
			path, _ = canonicalPath(path)
		}
		if matched := matchRoute(r.Method, path); matched != nil {
			responseSchema = contractData.Schemas[matched.Schema]
		}
		if responseSchema == nil {
			fail(w, 501, "floci-gws: partial response schema is not implemented for this route")
			return
		}
		p := parser{text: mask}
		selected, err := p.list(false)
		if err == nil {
			err = validate(selected, responseSchema)
		}
		if err != nil {
			fail(w, 400, err.Error())
			return
		}
		buffer := &responseBuffer{headers: make(http.Header)}
		next.ServeHTTP(buffer, r.WithContext(context.WithValue(r.Context(), selectionKey{}, selected)))
		body := buffer.body.Bytes()
		if buffer.status < 400 && buffer.status != 204 {
			var value any
			decoder := json.NewDecoder(bytes.NewReader(body))
			decoder.UseNumber()
			var extra any
			if err := decoder.Decode(&value); err == nil && decoder.Decode(&extra) == io.EOF {
				if projected, err := json.Marshal(project(value, selected)); err == nil {
					body = projected
				}
			}
		}
		for key, values := range buffer.headers {
			if key == "Content-Length" {
				continue
			}
			w.Header()[key] = values
		}
		if buffer.status == 0 {
			buffer.status = 200
		}
		w.WriteHeader(buffer.status)
		_, _ = w.Write(body)
	})
}

type responseBuffer struct {
	headers http.Header
	body    bytes.Buffer
	status  int
}

func (b *responseBuffer) Header() http.Header { return b.headers }
func (b *responseBuffer) WriteHeader(status int) {
	if b.status == 0 {
		b.status = status
	}
}
func (b *responseBuffer) Write(raw []byte) (int, error) {
	if b.status == 0 {
		b.status = 200
	}
	return b.body.Write(raw)
}
