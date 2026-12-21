package auth_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/team6083/part-numbers/internal/auth"
	"github.com/team6083/part-numbers/internal/httpx"
	"github.com/team6083/part-numbers/internal/testutil"
)

func TestMain(m *testing.M) { testutil.TestMain(m) }

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func setup(t *testing.T, env map[string]string) (*testutil.Issuer, *auth.Verifier, *clock) {
	t.Helper()
	iss := testutil.NewIssuer(t)
	cfg := testutil.Config(t, iss.URL, env)
	clk := &clock{t: time.Now()}
	v := auth.NewVerifier(cfg, auth.VerifierOptions{Now: clk.now, Logger: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))})
	return iss, v, clk
}

func wantKind(t *testing.T, err error, kind error) {
	t.Helper()
	if !errors.Is(err, kind) {
		t.Fatalf("err = %v, want kind %v", err, kind)
	}
}

func TestStartupDoesNotContactIdP(t *testing.T) {
	iss, _, _ := setup(t, nil)
	if iss.DiscoveryFetches() != 0 || iss.JWKSFetches() != 0 {
		t.Fatal("verifier contacted the IdP before the first verification")
	}
}

func TestValidToken(t *testing.T) {
	iss, v, _ := setup(t, nil)
	tk := iss.Token("u1")
	tk.Groups = []string{"/6083/mech"}
	tk.RealmRoles = []string{"a"}
	tk.ResourceAccess = map[string][]string{"portal": {"r"}}
	p, err := v.Verify(context.Background(), iss.Sign(t, tk))
	if err != nil {
		t.Fatal(err)
	}
	if p.Sub != "u1" || p.Name != "Test u1" || p.Email != "u1@example.com" || p.IsAdmin || !p.Allowed ||
		len(p.Groups) != 1 || p.RealmRoles[0] != "a" || p.ClientRoles[0] != "portal:r" || p.IsAnonymous() {
		t.Fatalf("%+v", p)
	}
	if iss.DiscoveryFetches() != 1 || iss.JWKSFetches() != 1 {
		t.Fatal("expected one fetch each")
	}
	if _, err := v.Verify(context.Background(), iss.Sign(t, tk)); err != nil || iss.JWKSFetches() != 1 {
		t.Fatalf("second verification should use the cache: %v", err)
	}
}

func TestNameFallbackAndGroupsClaim(t *testing.T) {
	iss, v, _ := setup(t, map[string]string{"OIDC_GROUPS_CLAIM": "teams"})
	tk := iss.Token("u1")
	tk.Name = ""
	tk.GroupsClaim = "teams"
	tk.Groups = []string{"/x"}
	p, err := v.Verify(context.Background(), iss.Sign(t, tk))
	if err != nil || p.Name != "u1" || len(p.Groups) != 1 || p.Groups[0] != "/x" {
		t.Fatalf("%v %+v", err, p)
	}
	var nilP *auth.Principal
	if !nilP.IsAnonymous() || nilP.ID() != "" {
		t.Fatal("nil principal must be anonymous")
	}
}

func TestRejections(t *testing.T) {
	iss, v, _ := setup(t, nil)
	mk := func(f func(*testutil.Token)) string {
		tk := iss.Token("u1")
		f(&tk)
		return iss.Sign(t, tk)
	}
	none := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`)) + "." +
		base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"u1","iss":"`+iss.URL+`","aud":"`+testutil.Audience+`","typ":"Bearer"}`)) + "."
	cases := map[string]string{
		"wrong aud":       iss.WrongAudience(t, "u1"),
		"wrong iss":       iss.WrongIssuer(t, "u1"),
		"expired":         iss.Expired(t, "u1"),
		"nbf future":      mk(func(tk *testutil.Token) { tk.NotBefore = time.Now().Add(5 * time.Minute) }),
		"typ ID":          iss.IDToken(t, "u1"),
		"typ Refresh":     mk(func(tk *testutil.Token) { tk.Typ = "Refresh" }),
		"typ Offline":     mk(func(tk *testutil.Token) { tk.Typ = "Offline" }),
		"typ missing":     mk(func(tk *testutil.Token) { tk.Typ = "" }),
		"HS256":           iss.HS256(t, "u1"),
		"alg none":        none,
		"no sub":          iss.NoSubject(t),
		"no exp":          mk(func(tk *testutil.Token) { tk.Expiry = time.Time{} }),
		"unknown kid":     mk(func(tk *testutil.Token) { tk.KID = "nope" }),
		"garbage":         "not.a.jwt",
		"empty":           "",
		"aud only others": mk(func(tk *testutil.Token) { tk.Audience = []string{"a", "b"} }),
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := v.Verify(context.Background(), raw)
			wantKind(t, err, auth.ErrUnauthenticated)
			if auth.AsAPIError(err).Status != http.StatusUnauthorized || auth.AsAPIError(err).Code != "unauthenticated" {
				t.Fatalf("api error = %+v", auth.AsAPIError(err))
			}
		})
	}
}

func TestSkewAndMultiAudience(t *testing.T) {
	iss, v, _ := setup(t, nil)
	tk := iss.Token("u1")
	tk.NotBefore = time.Now().Add(30 * time.Second) // inside the 60s skew
	if _, err := v.Verify(context.Background(), iss.Sign(t, tk)); err != nil {
		t.Fatalf("nbf within skew rejected: %v", err)
	}
	tk = iss.Token("u1")
	tk.Expiry = time.Now().Add(-30 * time.Second)
	if _, err := v.Verify(context.Background(), iss.Sign(t, tk)); err != nil {
		t.Fatalf("exp within skew rejected: %v", err)
	}
	tk = iss.Token("u1")
	tk.Audience = []string{"other", testutil.Audience}
	if _, err := v.Verify(context.Background(), iss.Sign(t, tk)); err != nil {
		t.Fatalf("multi-valued aud rejected: %v", err)
	}
}

func TestUnknownKidRefetchAndRotation(t *testing.T) {
	iss, v, clk := setup(t, nil)
	ctx := context.Background()
	if _, err := v.Verify(ctx, iss.Sign(t, iss.Token("u1"))); err != nil {
		t.Fatal(err)
	}
	iss.RotateKey(t)
	if _, err := v.Verify(ctx, iss.Sign(t, iss.Token("u1"))); err != nil {
		t.Fatalf("token with a rotated key rejected: %v", err)
	}
	if got := iss.JWKSFetches(); got != 2 {
		t.Fatalf("jwks fetches = %d, want 2", got)
	}
	bogus := func() error {
		tk := iss.Token("u1")
		tk.KID = "bogus"
		_, err := v.Verify(ctx, iss.Sign(t, tk))
		return err
	}
	// Within a minute of the last refetch: no new fetch.
	for i := 0; i < 5; i++ {
		wantKind(t, bogus(), auth.ErrUnauthenticated)
	}
	if got := iss.JWKSFetches(); got != 2 {
		t.Fatalf("refetch not rate limited: %d fetches", got)
	}
	clk.advance(auth.RefetchInterval + time.Second)
	wantKind(t, bogus(), auth.ErrUnauthenticated)
	wantKind(t, bogus(), auth.ErrUnauthenticated)
	if got := iss.JWKSFetches(); got != 3 {
		t.Fatalf("fetches = %d, want 3", got)
	}
	if iss.DiscoveryFetches() != 1 {
		t.Fatalf("discovery fetched %d times", iss.DiscoveryFetches())
	}
}

func TestIdPDownWithCache(t *testing.T) {
	iss, v, clk := setup(t, nil)
	ctx := context.Background()
	if _, err := v.Verify(ctx, iss.Sign(t, iss.Token("u1"))); err != nil {
		t.Fatal(err)
	}
	iss.SetDown(true)
	if _, err := v.Verify(ctx, iss.Sign(t, iss.Token("u1"))); err != nil {
		t.Fatalf("cached keys not used while IdP is down: %v", err)
	}
	// Unknown kid while down: refetch fails, old cache kept, 401 not 503.
	tk := iss.Token("u1")
	tk.KID = "other"
	_, err := v.Verify(ctx, iss.Sign(t, tk))
	wantKind(t, err, auth.ErrUnauthenticated)
	clk.advance(2 * time.Minute)
	if _, err := v.Verify(ctx, iss.Sign(t, iss.Token("u1"))); err != nil {
		t.Fatalf("old cache dropped after failed refetch: %v", err)
	}
}

func TestIdPDownWithoutCache(t *testing.T) {
	iss, v, clk := setup(t, nil)
	ctx := context.Background()
	iss.SetDown(true)
	raw := iss.Sign(t, iss.Token("u1"))
	_, err := v.Verify(ctx, raw)
	wantKind(t, err, auth.ErrUpstream)
	if ae := auth.AsAPIError(err); ae.Status != http.StatusServiceUnavailable || ae.Code != "upstream_unavailable" {
		t.Fatalf("api error = %+v", ae)
	}
	// Retry backoff: no extra hit on the IdP for immediate retries.
	hits := iss.DiscoveryFetches()
	_, err = v.Verify(ctx, raw)
	wantKind(t, err, auth.ErrUpstream)
	if iss.DiscoveryFetches() != hits {
		t.Fatal("IdP contacted again during backoff")
	}
	iss.SetDown(false)
	clk.advance(10 * time.Second)
	if _, err := v.Verify(ctx, raw); err != nil {
		t.Fatalf("did not recover after the IdP came back: %v", err)
	}
}

func TestRoles(t *testing.T) {
	iss, v, _ := setup(t, map[string]string{"ALLOWED_ROLES": "staff,portal:user", "ADMIN_ROLES": "pn-admin,portal:root"})
	ctx := context.Background()
	verify := func(f func(*testutil.Token)) (*auth.Principal, error) {
		tk := iss.Token("u1")
		f(&tk)
		return v.Verify(ctx, iss.Sign(t, tk))
	}
	_, err := verify(func(tk *testutil.Token) {})
	wantKind(t, err, auth.ErrMissingRole)
	if ae := auth.AsAPIError(err); ae.Status != 403 || ae.Code != "missing_role" {
		t.Fatalf("%+v", ae)
	}
	if _, err = verify(func(tk *testutil.Token) { tk.RealmRoles = []string{"other"} }); !errors.Is(err, auth.ErrMissingRole) {
		t.Fatal("unrelated role allowed")
	}
	// A client role with the same name as an allowed realm role does not count.
	if _, err = verify(func(tk *testutil.Token) { tk.ResourceAccess = map[string][]string{"x": {"staff"}} }); !errors.Is(err, auth.ErrMissingRole) {
		t.Fatal("client role matched a realm role entry")
	}
	p, err := verify(func(tk *testutil.Token) { tk.RealmRoles = []string{"staff", "noise"} })
	if err != nil || !p.Allowed || p.IsAdmin || len(p.Roles) != 1 || p.Roles[0] != "staff" {
		t.Fatalf("%v %+v", err, p)
	}
	p, err = verify(func(tk *testutil.Token) { tk.ResourceAccess = map[string][]string{"portal": {"user", "x"}} })
	if err != nil || p.IsAdmin || len(p.Roles) != 1 || p.Roles[0] != "portal:user" {
		t.Fatalf("%v %+v", err, p)
	}
	p, err = verify(func(tk *testutil.Token) { tk.RealmRoles = []string{"pn-admin"} })
	if err != nil || !p.IsAdmin || !p.Allowed || p.Roles[0] != "pn-admin" {
		t.Fatalf("%v %+v", err, p)
	}
	p, err = verify(func(tk *testutil.Token) { tk.ResourceAccess = map[string][]string{"portal": {"root"}} })
	if err != nil || !p.IsAdmin || p.Roles[0] != "portal:root" {
		t.Fatalf("admin via client role: %v %+v", err, p)
	}
}

func TestAllowedRolesUnset(t *testing.T) {
	iss, v, _ := setup(t, nil)
	p, err := v.Verify(context.Background(), iss.Sign(t, iss.Token("u1")))
	if err != nil || !p.Allowed || len(p.Roles) != 0 {
		t.Fatalf("%v %+v", err, p)
	}
}

func TestGroupWarnOnce(t *testing.T) {
	iss := testutil.NewIssuer(t)
	cfg := testutil.Config(t, iss.URL, nil)
	var buf bytes.Buffer
	v := auth.NewVerifier(cfg, auth.VerifierOptions{Logger: slog.New(slog.NewTextHandler(&buf, nil))})
	for i := 0; i < 3; i++ {
		tk := iss.Token("u1")
		tk.Groups = []string{"/ok", "no-slash"}
		if _, err := v.Verify(context.Background(), iss.Sign(t, tk)); err != nil {
			t.Fatal(err)
		}
	}
	if n := strings.Count(buf.String(), "not a full path"); n != 1 {
		t.Fatalf("warn lines = %d\n%s", n, buf.String())
	}
}

func TestAuthenticateHeader(t *testing.T) {
	iss := testutil.NewIssuer(t)
	cfg := testutil.Config(t, iss.URL, nil)
	a := &auth.Authenticator{Verifier: auth.NewVerifier(cfg, auth.VerifierOptions{})}
	do := func(h string) (*auth.Principal, error) {
		r := httptest.NewRequest("GET", "/x", nil)
		if h != "" {
			r.Header.Set("Authorization", h)
		}
		return a.Authenticate(r)
	}
	if p, err := do(""); p != nil || err != nil {
		t.Fatalf("anonymous: %v %v", p, err)
	}
	for _, h := range []string{"Basic abc", "Bearer", "Bearer ", "abc"} {
		if _, err := do(h); !errors.Is(err, auth.ErrUnauthenticated) {
			t.Errorf("%q: %v", h, err)
		}
	}
	p, err := do("bearer " + iss.Sign(t, iss.Token("u1")))
	if err != nil || p.Sub != "u1" {
		t.Fatalf("%v %+v", err, p)
	}
	if ae := auth.AsAPIError(errors.New("boom")); ae.Status != 500 {
		t.Fatalf("%+v", ae)
	}
	var _ *httpx.APIError = auth.AsAPIError(nil)
}
