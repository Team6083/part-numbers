package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/team6083/part-numbers/internal/config"
)

const (
	// RefetchInterval is the minimum time between two JWKS refetches caused by
	// unknown key ids (process-wide).
	RefetchInterval = time.Minute
	// initialBackoff limits how often a verifier with no usable keys retries
	// the IdP, so a down IdP is not hit by every request.
	initialBackoff = 5 * time.Second
	fetchTimeout   = 10 * time.Second
	maxFetchBody   = 1 << 20
)

// parseAlgs is the set of algorithms the JWT parser will even look at: the
// asymmetric ones. "none" and HS* are never in it. Which of them is actually
// accepted for a token is decided by the JWKS key, not by the token header.
var parseAlgs = []jose.SignatureAlgorithm{
	jose.RS256, jose.RS384, jose.RS512, jose.PS256, jose.PS384, jose.PS512,
	jose.ES256, jose.ES384, jose.ES512, jose.EdDSA,
}

// VerifierOptions are optional Verifier settings.
type VerifierOptions struct {
	Logger     *slog.Logger
	HTTPClient *http.Client
	// Now overrides the clock (tests).
	Now func() time.Time
}

// Verifier validates access tokens against the configured issuer. It contacts
// the IdP lazily, on the first verification.
type Verifier struct {
	cfg    *config.Config
	log    *slog.Logger
	client *http.Client
	now    func() time.Time

	groupWarn sync.Once

	fetchMu     sync.Mutex // serializes fetches
	mu          sync.RWMutex
	keys        []usableKey
	loaded      bool
	jwksURI     string
	lastRefetch time.Time // last unknown-kid refetch attempt
	lastFailure time.Time // last failed initial load
}

type usableKey struct {
	key jose.JSONWebKey
	alg jose.SignatureAlgorithm
}

// NewVerifier builds a verifier; it performs no network I/O.
func NewVerifier(cfg *config.Config, opts VerifierOptions) *Verifier {
	v := &Verifier{cfg: cfg, log: opts.Logger, client: opts.HTTPClient, now: opts.Now}
	if v.log == nil {
		v.log = slog.Default()
	}
	if v.client == nil {
		v.client = &http.Client{Timeout: fetchTimeout}
	}
	if v.now == nil {
		v.now = time.Now
	}
	return v
}

type tokenClaims struct {
	Typ         string `json:"typ"`
	Email       string `json:"email"`
	RealmAccess struct {
		Roles []string `json:"roles"`
	} `json:"realm_access"`
	ResourceAccess map[string]struct {
		Roles []string `json:"roles"`
	} `json:"resource_access"`
}

// Verify checks raw as an access token (standard, case A) and returns the
// caller. Errors are *Error values: ErrUnauthenticated, ErrMissingRole or
// ErrUpstream.
func (v *Verifier) Verify(ctx context.Context, raw string) (*Principal, error) {
	tok, err := jwt.ParseSigned(raw, parseAlgs)
	if err != nil {
		return nil, unauthenticated("unparseable token", err)
	}
	if len(tok.Headers) != 1 {
		return nil, unauthenticated("unexpected signature count", nil)
	}
	hdr := tok.Headers[0]

	key, err := v.keyFor(ctx, hdr.KeyID)
	if err != nil {
		return nil, err
	}
	// The algorithm must be the one the IdP publishes for this key; the
	// header only has to agree with it.
	if hdr.Algorithm != string(key.alg) {
		return nil, unauthenticated("algorithm does not match the key", nil)
	}

	var std jwt.Claims
	var claims tokenClaims
	var all map[string]any
	if err := tok.Claims(key.key.Key, &std, &claims, &all); err != nil {
		return nil, unauthenticated("signature or claims invalid", err)
	}
	if std.Expiry == nil {
		return nil, unauthenticated("exp missing", nil)
	}
	err = std.ValidateWithLeeway(jwt.Expected{
		Issuer:      v.cfg.OIDCIssuer,
		AnyAudience: jwt.Audience{v.cfg.OIDCAudience},
		Time:        v.now(),
	}, v.cfg.OIDCClockSkew)
	if err != nil {
		return nil, unauthenticated("claim check failed", err)
	}
	if std.Subject == "" {
		return nil, unauthenticated("sub missing", nil)
	}
	if claims.Typ != "Bearer" {
		return nil, unauthenticated(fmt.Sprintf("token typ %q is not Bearer", claims.Typ), nil)
	}

	name, _ := all["name"].(string)
	if name == "" {
		name, _ = all["preferred_username"].(string)
	}
	if name == "" {
		name = std.Subject
	}
	realm := claims.RealmAccess.Roles
	var client []string
	for c, ra := range claims.ResourceAccess {
		for _, r := range ra.Roles {
			client = append(client, c+":"+r)
		}
	}
	groups := v.groups(all[v.cfg.OIDCGroupsClaim])

	p := NewPrincipal(v.cfg, std.Subject, name, claims.Email, groups, realm, client)
	p.Profile = nameProfile(all)
	if !p.Allowed {
		return nil, &Error{Kind: ErrMissingRole, Reason: "no ALLOWED_ROLES role", Principal: p}
	}
	return p, nil
}

// groups reads the groups claim (a list of strings, or a single string) and
// warns once per process start about entries that are not full paths.
func (v *Verifier) groups(raw any) []string {
	var out []string
	switch g := raw.(type) {
	case []any:
		for _, e := range g {
			if s, ok := e.(string); ok && s != "" {
				out = append(out, s)
			}
		}
	case string:
		if g != "" {
			out = append(out, g)
		}
	}
	for _, s := range out {
		if !strings.HasPrefix(s, "/") {
			v.groupWarn.Do(func() {
				v.log.Warn("group claim entry is not a full path; it only matches bindings by exact equality",
					slog.String("claim", v.cfg.OIDCGroupsClaim), slog.String("group", s))
			})
			break
		}
	}
	return out
}

// keyFor finds the signing key for kid, loading the JWKS on first use and
// refetching (at most once per RefetchInterval) for unknown kids.
func (v *Verifier) keyFor(ctx context.Context, kid string) (usableKey, error) {
	if !v.isLoaded() {
		if err := v.refresh(ctx, true); err != nil {
			return usableKey{}, err
		}
	}
	if k, ok := v.find(kid); ok {
		return k, nil
	}
	_ = v.refresh(ctx, false) // failure keeps the old cache
	if k, ok := v.find(kid); ok {
		return k, nil
	}
	return usableKey{}, unauthenticated("unknown key id", nil)
}

func (v *Verifier) isLoaded() bool {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return v.loaded
}

func (v *Verifier) find(kid string) (usableKey, bool) {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if kid == "" {
		if len(v.keys) == 1 {
			return v.keys[0], true
		}
		return usableKey{}, false
	}
	for _, k := range v.keys {
		if k.key.KeyID == kid {
			return k, true
		}
	}
	return usableKey{}, false
}

// refresh loads discovery and the JWKS. initial is true when there is no
// usable key yet: a failure then is ErrUpstream. Otherwise it is a
// rate-limited refetch and failures are swallowed.
func (v *Verifier) refresh(ctx context.Context, initial bool) error {
	v.fetchMu.Lock()
	defer v.fetchMu.Unlock()
	now := v.now()

	if initial {
		if v.isLoaded() { // someone else loaded while we waited
			return nil
		}
		v.mu.RLock()
		failed := v.lastFailure
		v.mu.RUnlock()
		if !failed.IsZero() && now.Sub(failed) < initialBackoff {
			return &Error{Kind: ErrUpstream, Reason: "no signing keys (retry backoff)"}
		}
	} else {
		v.mu.RLock()
		last := v.lastRefetch
		v.mu.RUnlock()
		if !last.IsZero() && now.Sub(last) < RefetchInterval {
			return nil
		}
		v.mu.Lock()
		v.lastRefetch = now
		v.mu.Unlock()
	}

	keys, uri, err := v.fetch(ctx)
	v.mu.Lock()
	defer v.mu.Unlock()
	if err != nil {
		if initial {
			v.lastFailure = now
		}
		v.log.Warn("fetching signing keys failed", slog.String("error", err.Error()), slog.Bool("cached", v.loaded))
		if initial {
			return &Error{Kind: ErrUpstream, Reason: "no signing keys", Cause: err}
		}
		return err
	}
	if len(keys) == 0 {
		err := fmt.Errorf("JWKS has no usable signing keys")
		if initial {
			v.lastFailure = now
			return &Error{Kind: ErrUpstream, Reason: "no signing keys", Cause: err}
		}
		return err // keep old keys
	}
	v.keys, v.loaded, v.jwksURI = keys, true, uri
	return nil
}

func (v *Verifier) fetch(ctx context.Context) ([]usableKey, string, error) {
	v.mu.RLock()
	uri := v.jwksURI
	v.mu.RUnlock()
	if uri == "" {
		var disc struct {
			Issuer  string `json:"issuer"`
			JWKSURI string `json:"jwks_uri"`
		}
		discURL := strings.TrimRight(v.cfg.OIDCIssuer, "/") + "/.well-known/openid-configuration"
		if err := v.getJSON(ctx, discURL, &disc); err != nil {
			return nil, "", fmt.Errorf("discovery: %w", err)
		}
		if strings.TrimRight(disc.Issuer, "/") != strings.TrimRight(v.cfg.OIDCIssuer, "/") {
			return nil, "", fmt.Errorf("discovery issuer %q does not match OIDC_ISSUER", disc.Issuer)
		}
		if disc.JWKSURI == "" {
			return nil, "", fmt.Errorf("discovery has no jwks_uri")
		}
		uri = disc.JWKSURI
	}
	var set jose.JSONWebKeySet
	if err := v.getJSON(ctx, uri, &set); err != nil {
		return nil, "", fmt.Errorf("jwks: %w", err)
	}
	var out []usableKey
	for _, k := range set.Keys {
		if uk, ok := usable(k); ok {
			out = append(out, uk)
		}
	}
	return out, uri, nil
}

// usable keeps only public signature keys with an asymmetric algorithm. A key
// without "alg" defaults to RS256 (RSA) or the curve's algorithm.
func usable(k jose.JSONWebKey) (usableKey, bool) {
	if k.Use != "sig" || !k.Valid() || !k.IsPublic() {
		return usableKey{}, false
	}
	alg := jose.SignatureAlgorithm(k.Algorithm)
	if alg == "" {
		alg = defaultAlg(k)
	}
	for _, a := range parseAlgs {
		if a == alg {
			return usableKey{key: k, alg: alg}, true
		}
	}
	return usableKey{}, false
}

func (v *Verifier) getJSON(ctx context.Context, url string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := v.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("GET %s: status %d", url, resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, maxFetchBody)).Decode(dst)
}

func defaultAlg(k jose.JSONWebKey) jose.SignatureAlgorithm {
	switch pub := k.Key.(type) {
	case *ecdsa.PublicKey:
		switch pub.Curve.Params().BitSize {
		case 384:
			return jose.ES384
		case 521:
			return jose.ES512
		}
		return jose.ES256
	case ed25519.PublicKey:
		return jose.EdDSA
	default:
		return jose.RS256
	}
}
