package apitest

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/team6083/part-numbers/internal/testutil"
)

// Resp is a recorded API response.
type Resp struct {
	Status int
	Header http.Header
	Body   []byte
}

// JSON decodes the body into a generic map (fails the test when it is not a
// JSON object).
func (r *Resp) JSON(t testing.TB) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(r.Body, &m); err != nil {
		t.Fatalf("response is not a JSON object (%d): %v\n%s", r.Status, err, r.Body)
	}
	return m
}

// Decode decodes the body into v.
func (r *Resp) Decode(t testing.TB, v any) {
	t.Helper()
	if err := json.Unmarshal(r.Body, v); err != nil {
		t.Fatalf("decode response (%d): %v\n%s", r.Status, err, r.Body)
	}
}

// ErrorCode returns error.code of an error response ("" when absent).
func (r *Resp) ErrorCode() string {
	var e struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(r.Body, &e)
	return e.Error.Code
}

// FieldErrors returns details.fields of an error response keyed by field.
func (r *Resp) FieldErrors() map[string]string {
	var e struct {
		Error struct {
			Details struct {
				Fields []struct{ Field, Code string } `json:"fields"`
			} `json:"details"`
		} `json:"error"`
	}
	_ = json.Unmarshal(r.Body, &e)
	out := map[string]string{}
	for _, f := range e.Error.Details.Fields {
		out[f.Field] = f.Code
	}
	return out
}

// CallOption adjusts one request.
type CallOption func(*call)

type call struct {
	headers map[string]string
	skipReq bool
	rawBody []byte
	hasRaw  bool
}

// IfMatch sets the If-Match header.
func IfMatch(etag string) CallOption { return Header("If-Match", etag) }

// Header sets a request header.
func Header(k, v string) CallOption {
	return func(c *call) {
		if c.headers == nil {
			c.headers = map[string]string{}
		}
		c.headers[k] = v
	}
}

// InvalidRequest skips validating the request against the OpenAPI document.
// Use it for requests that are deliberately malformed (unknown fields, a
// missing If-Match, bad enum values); the response is still validated.
func InvalidRequest() CallOption { return func(c *call) { c.skipReq = true } }

// RawBody sends body as is instead of JSON-encoding a value (implies
// InvalidRequest).
func RawBody(body []byte) CallOption {
	return func(c *call) { c.rawBody, c.hasRaw, c.skipReq = body, true, true }
}

// Do sends method path to the API handler in-process and returns the response.
// path is relative to /api/v1 (for example "/orgs/6083") and may carry a query.
// token is a bearer token ("" sends none). body is JSON-encoded unless nil.
// Both the request and the response are validated against api/openapi.yaml; a
// mismatch fails the test (t.Errorf).
func (e *Env) Do(t testing.TB, method, path, token string, body any, opts ...CallOption) *Resp {
	t.Helper()
	var c call
	for _, o := range opts {
		o(&c)
	}
	var payload []byte
	switch {
	case c.hasRaw:
		payload = c.rawBody
	case body != nil:
		var err error
		if payload, err = json.Marshal(body); err != nil {
			t.Fatalf("marshal body: %v", err)
		}
	}
	build := func() *http.Request {
		var rd io.Reader
		if payload != nil {
			rd = bytes.NewReader(payload)
		}
		req := httptest.NewRequest(method, "http://example.test/api/v1"+path, rd)
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		for k, v := range c.headers {
			req.Header.Set(k, v)
		}
		return req
	}
	if !c.skipReq {
		validate(t, build(), nil)
	}
	rec := httptest.NewRecorder()
	e.Handler.ServeHTTP(rec, build())
	res := rec.Result()
	data, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	// Validate with a fresh body reader; the validator consumes it.
	res.Body = io.NopCloser(bytes.NewReader(data))
	validate(t, build(), res)
	record(method, path, rec.Code)
	return &Resp{Status: rec.Code, Header: rec.Header(), Body: data}
}

// Bearer signs an access token for sub, with name "Test <sub>" and optional
// adjustments.
func (e *Env) Bearer(t testing.TB, sub string, mods ...func(*testutil.Token)) string {
	t.Helper()
	tok := e.Issuer.Token(sub)
	for _, m := range mods {
		m(&tok)
	}
	return e.Issuer.Sign(t, tok)
}

// AdminToken is a bearer token of a server admin (realm role testutil.AdminRole).
func (e *Env) AdminToken(t testing.TB, sub string) string {
	return e.Bearer(t, sub, func(tk *testutil.Token) { tk.RealmRoles = []string{testutil.AdminRole} })
}

// WithGroups sets the token's groups claim.
func WithGroups(groups ...string) func(*testutil.Token) {
	return func(tk *testutil.Token) { tk.Groups = groups }
}

// WithRealmRoles sets the token's realm roles.
func WithRealmRoles(roles ...string) func(*testutil.Token) {
	return func(tk *testutil.Token) { tk.RealmRoles = roles }
}
