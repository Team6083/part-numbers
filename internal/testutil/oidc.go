package testutil

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

// Issuer is an in-process OIDC provider: it serves discovery and a JWKS and
// signs access tokens, so tests need no Keycloak.
type Issuer struct {
	// URL is the issuer URL (the httptest server's base URL).
	URL string

	srv *httptest.Server

	mu     sync.Mutex
	keys   []signingKey // all published keys; the last one signs
	down   bool
	nkeys  int
	hits   atomic.Int64
	jwkHit atomic.Int64

	tokenFail bool
	tokenTTL  time.Duration
	// tokenDelay holds back every answer of the token endpoint.
	tokenDelay time.Duration
	tokenHit   atomic.Int64
	// tokenRequestID is the X-Request-ID of the last token request.
	tokenRequestID string
}

type signingKey struct {
	kid  string
	priv *rsa.PrivateKey
}

// NewIssuer starts the issuer and stops it when the test ends.
func NewIssuer(tb testing.TB) *Issuer {
	tb.Helper()
	i := &Issuer{tokenTTL: 5 * time.Minute}
	i.addKey(tb)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		i.hits.Add(1)
		if i.isDown() {
			http.Error(w, "down", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                                i.URL,
			"jwks_uri":                              i.URL + "/protocol/openid-connect/certs",
			"token_endpoint":                        i.URL + "/protocol/openid-connect/token",
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("GET /protocol/openid-connect/certs", func(w http.ResponseWriter, r *http.Request) {
		i.jwkHit.Add(1)
		if i.isDown() {
			http.Error(w, "down", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(i.jwks())
	})
	mux.HandleFunc("POST /protocol/openid-connect/token", i.serveToken(tb))
	i.srv = httptest.NewServer(mux)
	i.URL = i.srv.URL
	tb.Cleanup(i.srv.Close)
	return i
}

func (i *Issuer) addKey(tb testing.TB) {
	tb.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		tb.Fatalf("generate key: %v", err)
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	i.nkeys++
	i.keys = append(i.keys, signingKey{kid: fmt.Sprintf("test-key-%d", i.nkeys), priv: priv})
}

// RotateKey publishes a new key and signs future tokens with it. Older keys
// stay published, as during a real rotation.
func (i *Issuer) RotateKey(tb testing.TB) { i.addKey(tb) }

// SetDown makes discovery and the JWKS endpoint answer 500.
func (i *Issuer) SetDown(down bool) {
	i.mu.Lock()
	i.down = down
	i.mu.Unlock()
}

func (i *Issuer) isDown() bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.down
}

// serviceBasicAuth checks client_secret_basic: the service account in the
// Authorization header, id and secret form encoded.
func serviceBasicAuth(r *http.Request) bool {
	user, pass, ok := r.BasicAuth()
	if !ok {
		return false
	}
	id, err := url.QueryUnescape(user)
	if err != nil || id != ServiceClientID {
		return false
	}
	secret, err := url.QueryUnescape(pass)
	return err == nil && secret == ServiceClientSecret
}

// serveToken is the client credentials grant for the one service account
// (ServiceClientID), authenticated with client_secret_basic only; its tokens
// have the audience PartbookAudience.
func (i *Issuer) serveToken(tb testing.TB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		i.tokenHit.Add(1)
		i.mu.Lock()
		fail, ttl, delay := i.down || i.tokenFail, i.tokenTTL, i.tokenDelay
		i.tokenRequestID = r.Header.Get("X-Request-ID")
		i.mu.Unlock()
		if delay > 0 {
			// With the body read, the server notices a caller that gives up.
			_ = r.ParseForm()
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
				return
			}
		}
		switch {
		case fail:
			http.Error(w, "down", http.StatusInternalServerError)
		case !serviceBasicAuth(r) || r.PostFormValue("grant_type") != "client_credentials" ||
			r.PostForm.Has("client_id") || r.PostForm.Has("client_secret"):
			http.Error(w, "invalid_client", http.StatusUnauthorized)
		default:
			t := i.Token("service-account-" + ServiceClientID)
			t.Audience = []string{PartbookAudience}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": i.Sign(tb, t), "token_type": "Bearer", "expires_in": int(ttl / time.Second),
			})
		}
	}
}

// SetTokenFail makes the token endpoint answer 500.
func (i *Issuer) SetTokenFail(fail bool) {
	i.mu.Lock()
	i.tokenFail = fail
	i.mu.Unlock()
}

// SetTokenDelay delays every answer of the token endpoint by d.
func (i *Issuer) SetTokenDelay(d time.Duration) {
	i.mu.Lock()
	i.tokenDelay = d
	i.mu.Unlock()
}

// SetTokenTTL sets the expires_in of service-account tokens.
func (i *Issuer) SetTokenTTL(d time.Duration) {
	i.mu.Lock()
	i.tokenTTL = d
	i.mu.Unlock()
}

// TokenRequests counts requests to the token endpoint.
func (i *Issuer) TokenRequests() int64 { return i.tokenHit.Load() }

// TokenRequestID is the X-Request-ID of the last token request.
func (i *Issuer) TokenRequestID() string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.tokenRequestID
}

// DiscoveryFetches and JWKSFetches count requests to the two endpoints.
func (i *Issuer) DiscoveryFetches() int64 { return i.hits.Load() }
func (i *Issuer) JWKSFetches() int64      { return i.jwkHit.Load() }

func (i *Issuer) jwks() jose.JSONWebKeySet {
	i.mu.Lock()
	defer i.mu.Unlock()
	var set jose.JSONWebKeySet
	for _, k := range i.keys {
		set.Keys = append(set.Keys, jose.JSONWebKey{Key: &k.priv.PublicKey, KeyID: k.kid, Use: "sig", Algorithm: "RS256"})
	}
	return set
}

func (i *Issuer) signer() signingKey {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.keys[len(i.keys)-1]
}

// Token describes an access token. The zero value is not valid; start from
// Issuer.Token and adjust fields. Extra claims are merged last and override.
type Token struct {
	Issuer            string
	Audience          []string
	Subject           string
	Name              string
	PreferredUsername string
	Email             string
	Typ               string // "Bearer" for access tokens
	Groups            []string
	GroupsClaim       string // defaults to "groups"
	RealmRoles        []string
	ResourceAccess    map[string][]string // client id -> roles
	IssuedAt          time.Time
	NotBefore         time.Time
	Expiry            time.Time
	Extra             map[string]any
	OmitSubject       bool
	// HS256Secret, if set, signs with HS256 instead of RS256.
	HS256Secret []byte
	// KID overrides the key id in the header (for unknown-kid tests).
	KID string
}

// Token returns a valid access token description for subject sub.
func (i *Issuer) Token(sub string) Token {
	now := time.Now()
	return Token{
		Issuer: i.URL, Audience: []string{Audience}, Subject: sub, Name: "Test " + sub,
		PreferredUsername: sub, Email: sub + "@example.com", Typ: "Bearer",
		IssuedAt: now, NotBefore: now.Add(-time.Minute), Expiry: now.Add(time.Hour),
	}
}

// Sign signs t and returns the compact JWT. Mutating helpers below produce
// the bad tokens needed by authentication tests.
func (i *Issuer) Sign(tb testing.TB, t Token) string {
	tb.Helper()
	claims := map[string]any{}
	set := func(k string, v any) { claims[k] = v }
	if t.Issuer != "" {
		set("iss", t.Issuer)
	}
	if len(t.Audience) == 1 {
		set("aud", t.Audience[0])
	} else if len(t.Audience) > 1 {
		set("aud", t.Audience)
	}
	if !t.OmitSubject {
		set("sub", t.Subject)
	}
	if t.Name != "" {
		set("name", t.Name)
	}
	if t.PreferredUsername != "" {
		set("preferred_username", t.PreferredUsername)
	}
	if t.Email != "" {
		set("email", t.Email)
	}
	if t.Typ != "" {
		set("typ", t.Typ)
	}
	if !t.IssuedAt.IsZero() {
		set("iat", t.IssuedAt.Unix())
	}
	if !t.NotBefore.IsZero() {
		set("nbf", t.NotBefore.Unix())
	}
	if !t.Expiry.IsZero() {
		set("exp", t.Expiry.Unix())
	}
	if t.Groups != nil {
		gc := t.GroupsClaim
		if gc == "" {
			gc = "groups"
		}
		set(gc, t.Groups)
	}
	if t.RealmRoles != nil {
		set("realm_access", map[string]any{"roles": t.RealmRoles})
	}
	if t.ResourceAccess != nil {
		ra := map[string]any{}
		for c, roles := range t.ResourceAccess {
			ra[c] = map[string]any{"roles": roles}
		}
		set("resource_access", ra)
	}
	for k, v := range t.Extra {
		set(k, v)
	}

	var sig jose.SigningKey
	opts := (&jose.SignerOptions{}).WithType("JWT")
	if len(t.HS256Secret) > 0 {
		sig = jose.SigningKey{Algorithm: jose.HS256, Key: t.HS256Secret}
		if t.KID != "" {
			opts = opts.WithHeader("kid", t.KID)
		}
	} else {
		k := i.signer()
		kid := k.kid
		if t.KID != "" {
			kid = t.KID
		}
		sig = jose.SigningKey{Algorithm: jose.RS256, Key: jose.JSONWebKey{Key: k.priv, KeyID: kid, Use: "sig", Algorithm: "RS256"}}
	}
	signer, err := jose.NewSigner(sig, opts)
	if err != nil {
		tb.Fatalf("new signer: %v", err)
	}
	raw, err := jwt.Signed(signer).Claims(claims).Serialize()
	if err != nil {
		tb.Fatalf("sign: %v", err)
	}
	return raw
}

// Bad-token helpers. Each returns a signed token that a correct verifier must
// reject.

// WrongAudience returns a token whose aud does not include Audience.
func (i *Issuer) WrongAudience(tb testing.TB, sub string) string {
	t := i.Token(sub)
	t.Audience = []string{"some-other-api"}
	return i.Sign(tb, t)
}

// Expired returns a token that expired an hour ago.
func (i *Issuer) Expired(tb testing.TB, sub string) string {
	t := i.Token(sub)
	t.IssuedAt, t.NotBefore, t.Expiry = time.Now().Add(-2*time.Hour), time.Now().Add(-2*time.Hour), time.Now().Add(-time.Hour)
	return i.Sign(tb, t)
}

// NotYetValid returns a token whose nbf is an hour in the future.
func (i *Issuer) NotYetValid(tb testing.TB, sub string) string {
	t := i.Token(sub)
	t.NotBefore = time.Now().Add(time.Hour)
	return i.Sign(tb, t)
}

// IDToken returns a token with typ=ID, as an ID token would carry.
func (i *Issuer) IDToken(tb testing.TB, sub string) string {
	t := i.Token(sub)
	t.Typ = "ID"
	return i.Sign(tb, t)
}

// HS256 returns a token signed with a shared secret instead of RS256.
func (i *Issuer) HS256(tb testing.TB, sub string) string {
	t := i.Token(sub)
	t.HS256Secret = []byte("0123456789abcdef0123456789abcdef")
	return i.Sign(tb, t)
}

// NoSubject returns a token without a sub claim.
func (i *Issuer) NoSubject(tb testing.TB) string {
	t := i.Token("nobody")
	t.OmitSubject = true
	return i.Sign(tb, t)
}

// WrongIssuer returns a token whose iss is not this issuer.
func (i *Issuer) WrongIssuer(tb testing.TB, sub string) string {
	t := i.Token(sub)
	t.Issuer = "https://evil.example.com/realms/x"
	return i.Sign(tb, t)
}
