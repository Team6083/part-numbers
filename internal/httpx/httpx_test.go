package httpx

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/team6083/part-numbers/internal/metrics"
)

type errBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Details struct {
			Fields []FieldError `json:"fields"`
		} `json:"details"`
	} `json:"error"`
}

func decodeErr(t *testing.T, rr *httptest.ResponseRecorder) errBody {
	t.Helper()
	var b errBody
	if err := json.Unmarshal(rr.Body.Bytes(), &b); err != nil {
		t.Fatalf("body is not an error envelope: %q", rr.Body.String())
	}
	return b
}

func TestWriteErrorEnvelope(t *testing.T) {
	rr := httptest.NewRecorder()
	WriteError(rr, InvalidRequest("bad", FieldError{"name", FieldRequired, "Field is required."}))
	if rr.Code != 400 || !strings.HasPrefix(rr.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("%d %v", rr.Code, rr.Header())
	}
	b := decodeErr(t, rr)
	if b.Error.Code != "invalid_request" || len(b.Error.Details.Fields) != 1 || b.Error.Details.Fields[0].Field != "name" {
		t.Fatalf("%+v", b)
	}
	// details is always an object.
	rr = httptest.NewRecorder()
	WriteError(rr, Forbidden("no"))
	if !strings.Contains(rr.Body.String(), `"details":{}`) {
		t.Fatalf("body = %s", rr.Body.String())
	}
}

type payload struct {
	Name string `json:"name"`
	N    int    `json:"n"`
}

func decode(body string) (*APIError, payload) {
	var p payload
	r := httptest.NewRequest("POST", "/", strings.NewReader(body))
	return DecodeJSON(httptest.NewRecorder(), r, &p), p
}

func TestDecodeJSON(t *testing.T) {
	if err, p := decode(`{"name":"a","n":2}`); err != nil || p.Name != "a" || p.N != 2 {
		t.Fatalf("%v %+v", err, p)
	}
	cases := []struct {
		body   string
		status int
		code   string
		field  string
		fcode  string
	}{
		{`{"name":"a","bogus":1}`, 400, "invalid_request", "bogus", FieldUnknown},
		{`{"name":`, 400, "invalid_request", "", ""},
		{``, 400, "invalid_request", "", ""},
		{`{"n":"x"}`, 400, "invalid_request", "n", FieldInvalid},
		{`{"name":"a"} {"x":1}`, 400, "invalid_request", "", ""},
		{`{"name":"` + strings.Repeat("a", 1<<20) + `"}`, 413, "payload_too_large", "", ""},
	}
	for _, c := range cases {
		err, _ := decode(c.body)
		if err == nil || err.Status != c.status || err.Code != c.code {
			t.Errorf("%.30q: got %+v", c.body, err)
			continue
		}
		if c.field != "" {
			f := err.Details["fields"].([]FieldError)
			if f[0].Field != c.field || f[0].Code != c.fcode {
				t.Errorf("%.30q: fields %+v", c.body, f)
			}
		}
	}
}

func TestCheckName(t *testing.T) {
	cases := []struct {
		v        string
		min, max int
		want     string
	}{
		{"ok", 1, 5, ""},
		{"", 1, 5, FieldRequired},
		{"", 0, 5, ""},
		{" a", 1, 5, FieldSurroundingWhitespace},
		{"a\n", 1, 5, FieldSurroundingWhitespace},
		{"abcdef", 1, 5, FieldTooLong},
		{"漢字漢字漢", 1, 5, ""},
	}
	for _, c := range cases {
		got := ""
		if e := CheckName("name", c.v, c.min, c.max); e != nil {
			got = e.Code
		}
		if got != c.want {
			t.Errorf("%q: got %q want %q", c.v, got, c.want)
		}
	}
	var fe FieldErrors
	fe.Add(CheckName("a", "ok", 1, 5))
	if fe.Err() != nil {
		t.Error("expected no error")
	}
	fe.Add(CheckName("b", "", 1, 5))
	if e := fe.Err(); e == nil || e.Status != 400 {
		t.Error("expected 400")
	}
}

func TestIfMatch(t *testing.T) {
	cases := []struct {
		header  []string
		current int64
		status  int // 0 = ok
		code    string
	}{
		{nil, 3, 428, "if_match_required"},
		{[]string{`*`}, 3, 428, "if_match_required"},
		{[]string{`"3"`}, 3, 0, ""},
		{[]string{` "3" `}, 3, 0, ""},
		{[]string{`"2"`}, 3, 412, "version_conflict"},
		{[]string{`W/"3"`}, 3, 412, "version_conflict"},
		{[]string{`"abc"`}, 3, 412, "version_conflict"},
		{[]string{`3`}, 3, 400, "invalid_request"},
		{[]string{``}, 3, 400, "invalid_request"},
		{[]string{`"3", "4"`}, 3, 400, "invalid_request"},
		{[]string{`"3"`, `"4"`}, 3, 400, "invalid_request"},
		{[]string{`*, "3"`}, 3, 400, "invalid_request"},
	}
	for _, c := range cases {
		r := httptest.NewRequest("PATCH", "/", nil)
		for _, h := range c.header {
			r.Header.Add("If-Match", h)
		}
		err := CheckIfMatch(r, c.current)
		switch {
		case c.status == 0 && err != nil:
			t.Errorf("%q: unexpected %v", c.header, err)
		case c.status != 0 && (err == nil || err.Status != c.status || err.Code != c.code):
			t.Errorf("%q: got %+v want %d %s", c.header, err, c.status, c.code)
		}
		if c.status == 400 {
			f := err.Details["fields"].([]FieldError)
			if f[0].Field != "If-Match" {
				t.Errorf("%q: field %s", c.header, f[0].Field)
			}
		}
	}
	rr := httptest.NewRecorder()
	SetETag(rr, 12)
	if rr.Header().Get("ETag") != `"12"` {
		t.Fatal(rr.Header())
	}
}

func TestParsePageAndCursor(t *testing.T) {
	get := func(q string) (Page, *APIError) {
		return ParsePage(httptest.NewRequest("GET", "/?"+q, nil), 200)
	}
	if p, err := get(""); err != nil || p.Limit != 50 || p.Cursor != "" {
		t.Fatalf("%+v %v", p, err)
	}
	if p, _ := get("limit=1000"); p.Limit != 200 {
		t.Fatalf("clamp: %d", p.Limit)
	}
	if p, _ := get("limit=7&cursor=abc"); p.Limit != 7 || p.Cursor != "abc" {
		t.Fatalf("%+v", p)
	}
	for _, q := range []string{"limit=0", "limit=-3", "limit=abc", "limit=1.5"} {
		if _, err := get(q); err == nil || err.Status != 400 {
			t.Errorf("%s accepted", q)
		}
	}
	type cur struct{ After string }
	c := EncodeCursor(cur{"x"})
	var out cur
	if ok, err := DecodeCursor(c, &out); !ok || err != nil || out.After != "x" {
		t.Fatalf("%v %v %+v", ok, err, out)
	}
	if _, err := DecodeCursor("!!", &out); err == nil {
		t.Fatal("bad cursor accepted")
	}
	if ok, err := DecodeCursor("", &out); ok || err != nil {
		t.Fatal("empty cursor")
	}
	b, _ := json.Marshal(NewPaged[int](nil, ""))
	if string(b) != `{"items":[]}` {
		t.Fatalf("%s", b)
	}
}

func chain(t *testing.T, h http.Handler, origins ...string) (http.Handler, *bytes.Buffer, *metrics.Metrics) {
	t.Helper()
	var buf bytes.Buffer
	m := metrics.New()
	return Wrap(h, Options{
		Logger:  slog.New(slog.NewJSONHandler(&buf, nil)),
		Metrics: m, Version: "v1.2.3", Commit: "abc", CORSOrigins: origins,
	}), &buf, m
}

func testMux() *Mux {
	mux := NewMux()
	mux.HandleFunc("GET /api/v1/things/{id}", func(w http.ResponseWriter, r *http.Request) {
		WriteJSON(w, 200, map[string]string{"id": r.PathValue("id")})
	})
	mux.HandleFunc("GET /boom", func(http.ResponseWriter, *http.Request) { panic("secret internal detail") })
	return mux
}

func TestMiddlewareHeadersLogAndMetrics(t *testing.T) {
	h, buf, m := chain(t, testMux())
	r := httptest.NewRequest("GET", "/api/v1/things/42?token=hunter2", nil)
	r.Header.Set("Authorization", "Bearer secret-token")
	r.Header.Set("X-Request-ID", "req-1")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, r)

	if rr.Code != 200 {
		t.Fatal(rr.Code)
	}
	for k, v := range map[string]string{"X-Request-ID": "req-1", "X-App-Version": "v1.2.3", "X-App-Commit": "abc", "X-Content-Type-Options": "nosniff"} {
		if rr.Header().Get(k) != v {
			t.Errorf("%s = %q", k, rr.Header().Get(k))
		}
	}
	var entry map[string]any
	if err := json.Unmarshal(buf.Bytes(), &entry); err != nil {
		t.Fatalf("log: %v: %s", err, buf.String())
	}
	if entry["msg"] != "http_request" || entry["method"] != "GET" || entry["route"] != "/api/v1/things/{id}" ||
		entry["status"] != float64(200) || entry["request_id"] != "req-1" {
		t.Fatalf("entry = %v", entry)
	}
	if _, ok := entry["duration_ms"].(float64); !ok {
		t.Fatalf("duration_ms = %T", entry["duration_ms"])
	}
	if s := buf.String(); strings.Contains(s, "hunter2") || strings.Contains(s, "secret-token") {
		t.Fatalf("log leaks request data: %s", s)
	}
	if got := testutil.ToFloat64(m.HTTPRequests.WithLabelValues("/api/v1/things/{id}", "GET", "200")); got != 1 {
		t.Fatalf("counter = %v", got)
	}
}

func TestRequestIDGeneratedAndSanitised(t *testing.T) {
	h, _, _ := chain(t, testMux())
	for _, in := range []string{"", "bad id with spaces", strings.Repeat("a", 200)} {
		r := httptest.NewRequest("GET", "/api/v1/things/1", nil)
		if in != "" {
			r.Header.Set("X-Request-ID", in)
		}
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, r)
		id := rr.Header().Get("X-Request-ID")
		if id == "" || id == in || len(id) != 32 {
			t.Errorf("in=%q out=%q", in, id)
		}
	}
}

func TestRecoverReturns500WithoutInternals(t *testing.T) {
	h, buf, _ := chain(t, testMux())
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest("GET", "/boom", nil))
	if rr.Code != 500 || decodeErr(t, rr).Error.Code != "internal_error" {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
	if strings.Contains(rr.Body.String(), "secret internal detail") {
		t.Fatal("internal detail leaked to client")
	}
	if !strings.Contains(buf.String(), "secret internal detail") || !strings.Contains(buf.String(), `"status":500`) {
		t.Fatalf("panic not logged: %s", buf.String())
	}
	if rr.Header().Get("X-App-Version") != "v1.2.3" {
		t.Fatal("version header missing on 500")
	}
}

func TestMuxNotFoundAndMethodNotAllowed(t *testing.T) {
	h, _, m := chain(t, testMux())
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest("GET", "/nope", nil))
	if rr.Code != 404 || decodeErr(t, rr).Error.Code != "not_found" {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest("DELETE", "/api/v1/things/1", nil))
	if rr.Code != 405 || decodeErr(t, rr).Error.Code != "method_not_allowed" || !strings.Contains(rr.Header().Get("Allow"), "GET") {
		t.Fatalf("%d %s %v", rr.Code, rr.Body, rr.Header())
	}
	if got := testutil.ToFloat64(m.HTTPRequests.WithLabelValues("unmatched", "GET", "404")); got != 1 {
		t.Fatalf("unmatched counter = %v", got)
	}
}

func TestCORS(t *testing.T) {
	h, _, _ := chain(t, testMux(), "https://app.example.com")

	r := httptest.NewRequest("GET", "/api/v1/things/1", nil)
	r.Header.Set("Origin", "https://app.example.com")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, r)
	if rr.Header().Get("Access-Control-Allow-Origin") != "https://app.example.com" ||
		!strings.Contains(rr.Header().Get("Access-Control-Expose-Headers"), "ETag") ||
		rr.Header().Get("Access-Control-Allow-Credentials") != "" {
		t.Fatalf("%v", rr.Header())
	}

	r = httptest.NewRequest("OPTIONS", "/api/v1/things/1", nil)
	r.Header.Set("Origin", "https://app.example.com")
	r.Header.Set("Access-Control-Request-Method", "PATCH")
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, r)
	if rr.Code != 204 || rr.Header().Get("Access-Control-Max-Age") != "600" ||
		!strings.Contains(rr.Header().Get("Access-Control-Allow-Headers"), "If-Match") ||
		!strings.Contains(rr.Header().Get("Access-Control-Allow-Headers"), "If-None-Match") {
		t.Fatalf("%d %v", rr.Code, rr.Header())
	}

	// Another origin gets nothing; so does a prefix of the allowed one.
	for _, o := range []string{"https://evil.example.com", "https://app.example.com.evil.com"} {
		r = httptest.NewRequest("GET", "/api/v1/things/1", nil)
		r.Header.Set("Origin", o)
		rr = httptest.NewRecorder()
		h.ServeHTTP(rr, r)
		if rr.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Errorf("origin %s allowed", o)
		}
	}

	// No origins configured: no CORS headers at all.
	h2, _, _ := chain(t, testMux())
	r = httptest.NewRequest("GET", "/api/v1/things/1", nil)
	r.Header.Set("Origin", "https://app.example.com")
	rr = httptest.NewRecorder()
	h2.ServeHTTP(rr, r)
	if rr.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("CORS enabled without configuration")
	}
}

func TestPutPrecondition(t *testing.T) {
	cases := []struct {
		name        string
		none, match []string
		exists      bool
		current     int64
		status      int // 0 = ok
		code        string
		wantCreate  bool
	}{
		{name: "create", none: []string{`*`}, wantCreate: true},
		{name: "create padded", none: []string{` * `}, wantCreate: true},
		{name: "create but exists", none: []string{`*`}, exists: true, current: 2, status: 412, code: "version_conflict", wantCreate: true},
		{name: "replace", match: []string{`"2"`}, exists: true, current: 2},
		{name: "replace stale", match: []string{`"1"`}, exists: true, current: 2, status: 412, code: "version_conflict"},
		{name: "replace missing", match: []string{`"1"`}, status: 412, code: "version_conflict"},
		{name: "neither", status: 428, code: "if_match_required"},
		{name: "if-match star", match: []string{`*`}, status: 428, code: "if_match_required"},
		{name: "none not star", none: []string{`"2"`}, status: 400, code: "invalid_request"},
		{name: "two none", none: []string{`*`, `*`}, status: 400, code: "invalid_request"},
		{name: "both", none: []string{`*`}, match: []string{`"2"`}, status: 400, code: "invalid_request"},
		{name: "bad if-match", match: []string{`2`}, status: 400, code: "invalid_request"},
	}
	for _, c := range cases {
		r := httptest.NewRequest("PUT", "/", nil)
		for _, h := range c.none {
			r.Header.Add("If-None-Match", h)
		}
		for _, h := range c.match {
			r.Header.Add("If-Match", h)
		}
		p, err := ParsePutPrecondition(r)
		if err == nil {
			err = p.Check(c.exists, c.current)
		}
		switch {
		case c.status == 0 && err != nil:
			t.Errorf("%s: unexpected %v", c.name, err)
		case c.status != 0 && (err == nil || err.Status != c.status || err.Code != c.code):
			t.Errorf("%s: got %+v want %d %s", c.name, err, c.status, c.code)
		}
		if err == nil && p.CreateOnly != c.wantCreate {
			t.Errorf("%s: CreateOnly = %v", c.name, p.CreateOnly)
		}
	}
}
