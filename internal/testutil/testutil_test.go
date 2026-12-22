package testutil_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/team6083/part-numbers/internal/testutil"
)

func TestMain(m *testing.M) { testutil.TestMain(m) }

func fetchJWKS(t *testing.T, iss *testutil.Issuer) jose.JSONWebKeySet {
	t.Helper()
	var disc struct {
		Issuer  string `json:"issuer"`
		JWKSURI string `json:"jwks_uri"`
	}
	resp, err := http.Get(iss.URL + "/.well-known/openid-configuration")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if err := json.NewDecoder(resp.Body).Decode(&disc); err != nil || disc.Issuer != iss.URL {
		t.Fatalf("discovery: %v %+v", err, disc)
	}
	r2, err := http.Get(disc.JWKSURI)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r2.Body.Close() }()
	var set jose.JSONWebKeySet
	if err := json.NewDecoder(r2.Body).Decode(&set); err != nil {
		t.Fatal(err)
	}
	return set
}

func parse(t *testing.T, raw string, set jose.JSONWebKeySet) (*jwt.JSONWebToken, map[string]any, error) {
	t.Helper()
	tok, err := jwt.ParseSigned(raw, []jose.SignatureAlgorithm{jose.RS256})
	if err != nil {
		return nil, nil, err
	}
	kid := tok.Headers[0].KeyID
	keys := set.Key(kid)
	if len(keys) == 0 {
		return tok, nil, http.ErrNoCookie // "unknown kid"
	}
	var claims map[string]any
	if err := tok.Claims(keys[0], &claims); err != nil {
		return tok, nil, err
	}
	return tok, claims, nil
}

func TestIssuerTokensVerifyAgainstJWKS(t *testing.T) {
	iss := testutil.NewIssuer(t)
	set := fetchJWKS(t, iss)
	if len(set.Keys) != 1 || set.Keys[0].Use != "sig" || set.Keys[0].KeyID == "" {
		t.Fatalf("jwks = %+v", set)
	}

	tk := iss.Token("alice")
	tk.Groups = []string{"/6083/mech"}
	tk.RealmRoles = []string{"pn-admin"}
	tk.ResourceAccess = map[string][]string{"portal": {"editor"}}
	_, claims, err := parse(t, iss.Sign(t, tk), set)
	if err != nil {
		t.Fatal(err)
	}
	if claims["sub"] != "alice" || claims["iss"] != iss.URL || claims["aud"] != testutil.Audience || claims["typ"] != "Bearer" ||
		claims["email"] != "alice@example.com" {
		t.Fatalf("claims = %v", claims)
	}
	if g := claims["groups"].([]any); len(g) != 1 || g[0] != "/6083/mech" {
		t.Fatalf("groups = %v", claims["groups"])
	}
	if r := claims["realm_access"].(map[string]any)["roles"].([]any); r[0] != "pn-admin" {
		t.Fatalf("realm_access = %v", claims["realm_access"])
	}
	if r := claims["resource_access"].(map[string]any)["portal"].(map[string]any)["roles"].([]any); r[0] != "editor" {
		t.Fatalf("resource_access = %v", claims["resource_access"])
	}
}

func TestBadTokens(t *testing.T) {
	iss := testutil.NewIssuer(t)
	set := fetchJWKS(t, iss)

	_, c, err := parse(t, iss.WrongAudience(t, "a"), set)
	if err != nil || c["aud"] == testutil.Audience {
		t.Fatalf("wrong audience: %v %v", err, c["aud"])
	}
	_, c, err = parse(t, iss.Expired(t, "a"), set)
	if err != nil || c["exp"].(float64) > float64(time.Now().Unix()) {
		t.Fatalf("expired: %v %v", err, c["exp"])
	}
	_, c, err = parse(t, iss.IDToken(t, "a"), set)
	if err != nil || c["typ"] != "ID" {
		t.Fatalf("id token: %v %v", err, c["typ"])
	}
	_, c, err = parse(t, iss.NoSubject(t), set)
	if err != nil || c["sub"] != nil {
		t.Fatalf("no sub: %v %v", err, c["sub"])
	}
	_, c, err = parse(t, iss.WrongIssuer(t, "a"), set)
	if err != nil || c["iss"] == iss.URL {
		t.Fatalf("wrong issuer: %v %v", err, c["iss"])
	}
	// HS256 is rejected when only RS256 is allowed.
	if _, _, err := parse(t, iss.HS256(t, "a"), set); err == nil {
		t.Fatal("HS256 token accepted by an RS256-only parser")
	}
}

func TestRotateKeyAndOutage(t *testing.T) {
	iss := testutil.NewIssuer(t)
	old := iss.Sign(t, iss.Token("a"))
	iss.RotateKey(t)
	set := fetchJWKS(t, iss)
	if len(set.Keys) != 2 {
		t.Fatalf("keys after rotation = %d", len(set.Keys))
	}
	fresh := iss.Sign(t, iss.Token("a"))
	if _, _, err := parse(t, old, set); err != nil {
		t.Fatalf("old token: %v", err)
	}
	if _, _, err := parse(t, fresh, set); err != nil {
		t.Fatalf("new token: %v", err)
	}
	tk := iss.Token("a")
	tk.KID = "no-such-key"
	if _, _, err := parse(t, iss.Sign(t, tk), set); err == nil {
		t.Fatal("unknown kid resolved")
	}

	iss.SetDown(true)
	resp, err := http.Get(iss.URL + "/.well-known/openid-configuration")
	if err != nil || resp.StatusCode != 500 {
		t.Fatalf("down: %v %v", resp, err)
	}
	_ = resp.Body.Close()
	if iss.DiscoveryFetches() < 2 || iss.JWKSFetches() < 1 {
		t.Fatalf("counters %d %d", iss.DiscoveryFetches(), iss.JWKSFetches())
	}
}

func TestConfigAndStore(t *testing.T) {
	iss := testutil.NewIssuer(t)
	cfg := testutil.Config(t, iss.URL, map[string]string{"PUBLIC_PROJECTS_ENABLED": "true"})
	if cfg.OIDCIssuer != iss.URL || cfg.OIDCAudience != testutil.Audience || !cfg.PublicProjectsEnabled {
		t.Fatalf("%+v", cfg)
	}
	a, b := testutil.NewStore(t), testutil.NewStore(t)
	if a.Name() == b.Name() {
		t.Fatal("databases are not unique per call")
	}
}
