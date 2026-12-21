package httpx

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"runtime/debug"
	"strconv"
	"time"

	"github.com/team6083/part-numbers/internal/metrics"
)

// Options configures the standard middleware chain.
type Options struct {
	Logger  *slog.Logger
	Metrics *metrics.Metrics // optional
	Version string
	Commit  string
	// CORSOrigins are the exact allowed origins; empty disables CORS.
	CORSOrigins []string
	// SkipAccessLog, if set, suppresses the access log for a request (used by
	// the ops server for successful health checks).
	SkipAccessLog func(r *http.Request, status int) bool
	// ExpectedFailure, if set, marks a 5xx response as expected (for example
	// the readiness probe answering 503 while shutting down); it is then
	// logged at warn instead of error.
	ExpectedFailure func(r *http.Request, status int) bool
}

// Wrap applies the standard chain around h:
// request id, version and nosniff headers -> access log + metrics -> recover -> CORS -> h.
func Wrap(h http.Handler, o Options) http.Handler {
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	var out http.Handler = h
	out = cors(o.CORSOrigins)(out)
	out = recoverer(o.Logger)(out)
	out = accessLog(o)(out)
	out = baseHeaders(o)(out)
	return out
}

type ctxKey int

const (
	requestIDKey ctxKey = iota
	routeKey
)

// RequestID returns the request id stored by the middleware ("" if none).
func RequestID(ctx context.Context) string {
	s, _ := ctx.Value(requestIDKey).(string)
	return s
}

type routeInfo struct{ pattern string }

func setRoute(ctx context.Context, pattern string) {
	if ri, ok := ctx.Value(routeKey).(*routeInfo); ok {
		ri.pattern = pattern
	}
}

var validRequestID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

func newRequestID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func baseHeaders(o Options) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := r.Header.Get("X-Request-ID")
			if !validRequestID.MatchString(id) {
				id = newRequestID()
			}
			h := w.Header()
			h.Set("X-Request-ID", id)
			h.Set("X-App-Version", o.Version)
			h.Set("X-App-Commit", o.Commit)
			h.Set("X-Content-Type-Options", "nosniff")
			ctx := context.WithValue(r.Context(), requestIDKey, id)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// statusWriter records the status code and whether the header was sent.
type statusWriter struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (s *statusWriter) WriteHeader(code int) {
	if !s.wrote {
		s.status, s.wrote = code, true
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Write(b []byte) (int, error) {
	if !s.wrote {
		s.status, s.wrote = http.StatusOK, true
	}
	return s.ResponseWriter.Write(b)
}

func (s *statusWriter) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := s.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, errors.New("hijacking not supported")
}

func (s *statusWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func accessLog(o Options) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			ri := &routeInfo{}
			r = r.WithContext(context.WithValue(r.Context(), routeKey, ri))
			sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
			next.ServeHTTP(sw, r)

			elapsed := time.Since(start)
			route := routeLabel(ri.pattern)
			if o.Metrics != nil {
				o.Metrics.HTTPRequests.WithLabelValues(route, r.Method, strconv.Itoa(sw.status)).Inc()
				o.Metrics.HTTPDuration.WithLabelValues(route, r.Method).Observe(elapsed.Seconds())
			}
			if o.SkipAccessLog != nil && o.SkipAccessLog(r, sw.status) {
				return
			}
			level := slog.LevelInfo
			if sw.status >= 500 {
				level = slog.LevelError
				if o.ExpectedFailure != nil && o.ExpectedFailure(r, sw.status) {
					level = slog.LevelWarn
				}
			}
			// Never log the query string, Authorization or other headers.
			o.Logger.LogAttrs(r.Context(), level, "http_request",
				slog.String("method", r.Method),
				slog.String("route", route),
				slog.Int("status", sw.status),
				slog.Int64("duration_ms", elapsed.Milliseconds()),
				slog.String("request_id", RequestID(r.Context())),
			)
		})
	}
}

func recoverer(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				rec := recover()
				if rec == nil {
					return
				}
				if rec == http.ErrAbortHandler {
					panic(rec)
				}
				logger.LogAttrs(r.Context(), slog.LevelError, "panic",
					slog.Any("panic", rec),
					slog.String("stack", string(debug.Stack())),
					slog.String("request_id", RequestID(r.Context())),
				)
				if sw, ok := w.(*statusWriter); ok && sw.wrote {
					return // response already started; nothing more to send
				}
				WriteError(w, Internal())
			}()
			next.ServeHTTP(w, r)
		})
	}
}

const (
	corsAllowHeaders  = "Authorization, Content-Type, If-Match, If-None-Match, X-Request-ID"
	corsExposeHeaders = "ETag, Location, X-App-Version, X-App-Commit, X-Request-ID"
	corsAllowMethods  = "GET, POST, PUT, PATCH, DELETE, OPTIONS"
)

func cors(origins []string) func(http.Handler) http.Handler {
	if len(origins) == 0 {
		return func(next http.Handler) http.Handler { return next }
	}
	allowed := make(map[string]bool, len(origins))
	for _, o := range origins {
		allowed[o] = true
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origin := r.Header.Get("Origin")
			if origin == "" {
				next.ServeHTTP(w, r)
				return
			}
			h := w.Header()
			h.Add("Vary", "Origin")
			ok := allowed[origin]
			preflight := r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != ""
			if preflight {
				h.Add("Vary", "Access-Control-Request-Method")
				h.Add("Vary", "Access-Control-Request-Headers")
				if ok {
					h.Set("Access-Control-Allow-Origin", origin)
					h.Set("Access-Control-Allow-Methods", corsAllowMethods)
					h.Set("Access-Control-Allow-Headers", corsAllowHeaders)
					h.Set("Access-Control-Max-Age", "600")
				}
				w.WriteHeader(http.StatusNoContent)
				return
			}
			if ok {
				h.Set("Access-Control-Allow-Origin", origin)
				h.Set("Access-Control-Expose-Headers", corsExposeHeaders)
			}
			next.ServeHTTP(w, r)
		})
	}
}
