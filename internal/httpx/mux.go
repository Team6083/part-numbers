package httpx

import (
	"net/http"
	"strings"
)

// Mux wraps http.ServeMux so that unknown routes and wrong methods answer with
// the JSON error envelope, and so the matched route pattern reaches the access
// log and metrics middleware.
type Mux struct {
	mux      *http.ServeMux
	patterns []string
}

// Patterns returns every pattern registered so far, in registration order.
func (m *Mux) Patterns() []string { return append([]string(nil), m.patterns...) }

func NewMux() *Mux { return &Mux{mux: http.NewServeMux()} }

// Handle registers a handler for a "METHOD /path/{param}" pattern.
func (m *Mux) Handle(pattern string, h http.Handler) {
	m.patterns = append(m.patterns, pattern)
	m.mux.Handle(pattern, h)
}

// HandleFunc registers a handler function for a pattern.
func (m *Mux) HandleFunc(pattern string, h func(http.ResponseWriter, *http.Request)) {
	m.patterns = append(m.patterns, pattern)
	m.mux.HandleFunc(pattern, h)
}

func (m *Mux) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h, pattern := m.mux.Handler(r)
	if pattern != "" {
		setRoute(r.Context(), pattern)
		m.mux.ServeHTTP(w, r)
		return
	}
	// No route matched: ask the stdlib handler what it would answer.
	probe := &probeWriter{header: http.Header{}}
	h.ServeHTTP(probe, r)
	switch probe.status {
	case http.StatusMethodNotAllowed:
		WriteError(w, MethodNotAllowed(probe.header.Get("Allow")))
	case http.StatusNotFound:
		WriteError(w, NotFound("Resource not found."))
	default:
		// Redirects for non-canonical paths and the like.
		for k, v := range probe.header {
			w.Header()[k] = v
		}
		w.WriteHeader(probe.status)
	}
}

type probeWriter struct {
	header http.Header
	status int
}

func (p *probeWriter) Header() http.Header         { return p.header }
func (p *probeWriter) WriteHeader(s int)           { p.status = s }
func (p *probeWriter) Write(b []byte) (int, error) { return len(b), nil }

// routeLabel turns a ServeMux pattern into a metrics/log label: the method
// prefix is dropped (method is a separate field) and unmatched requests share
// one label so the cardinality stays bounded.
func routeLabel(pattern string) string {
	if pattern == "" {
		return "unmatched"
	}
	if _, rest, ok := strings.Cut(pattern, " "); ok {
		return strings.TrimSpace(rest)
	}
	return pattern
}
