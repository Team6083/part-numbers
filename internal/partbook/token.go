package partbook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// tokenMargin is how long before its expiry a token is replaced.
const tokenMargin = 30 * time.Second

// tokenSource obtains access tokens with the client credentials grant at the
// token endpoint named by the issuer's discovery document. The token and the
// secret never appear in errors or logs.
type tokenSource struct {
	issuer   string
	clientID string
	secret   string
	timeout  time.Duration
	http     *http.Client
	now      func() time.Time

	mu       sync.Mutex
	endpoint string // cached once discovery succeeded
	value    string
	expires  time.Time // when value stops being reused
	pending  *tokenFetch
}

// tokenFetch is one fetch that every concurrent caller waits for.
type tokenFetch struct {
	done  chan struct{}
	value string
	err   error
}

func (s *tokenSource) token(ctx context.Context) (string, error) {
	s.mu.Lock()
	if s.value != "" && s.now().Before(s.expires) {
		v := s.value
		s.mu.Unlock()
		return v, nil
	}
	f := s.pending
	if f == nil {
		f = &tokenFetch{done: make(chan struct{})}
		s.pending = f
		// Detached: a caller that goes away must not fail the others. Each
		// HTTP call is still bounded by the timeout.
		go s.run(context.WithoutCancel(ctx), f)
	}
	s.mu.Unlock()
	select {
	case <-f.done:
		return f.value, f.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (s *tokenSource) run(ctx context.Context, f *tokenFetch) {
	value, expires, err := s.fetch(ctx)
	s.mu.Lock()
	f.value, f.err = value, err
	if err == nil {
		s.value, s.expires = value, expires
	}
	s.pending = nil
	s.mu.Unlock()
	close(f.done)
}

// forget drops value if it is still the cached token.
func (s *tokenSource) forget(value string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.value == value {
		s.value = ""
	}
}

func (s *tokenSource) tokenEndpoint(ctx context.Context) (string, error) {
	s.mu.Lock()
	ep := s.endpoint
	s.mu.Unlock()
	if ep != "" {
		return ep, nil
	}
	var disc struct {
		Issuer        string `json:"issuer"`
		TokenEndpoint string `json:"token_endpoint"`
	}
	u := strings.TrimRight(s.issuer, "/") + "/.well-known/openid-configuration"
	if err := s.do(ctx, http.MethodGet, u, nil, &disc); err != nil {
		return "", fmt.Errorf("discovery: %w", err)
	}
	if strings.TrimRight(disc.Issuer, "/") != strings.TrimRight(s.issuer, "/") {
		return "", fmt.Errorf("discovery issuer %q does not match OIDC_ISSUER", disc.Issuer)
	}
	if disc.TokenEndpoint == "" {
		return "", errors.New("discovery has no token_endpoint")
	}
	s.mu.Lock()
	s.endpoint = disc.TokenEndpoint
	s.mu.Unlock()
	return disc.TokenEndpoint, nil
}

func (s *tokenSource) fetch(ctx context.Context) (string, time.Time, error) {
	ep, err := s.tokenEndpoint(ctx)
	if err != nil {
		return "", time.Time{}, err
	}
	form := url.Values{"grant_type": {"client_credentials"}}
	var res struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	start := s.now()
	if err := s.do(ctx, http.MethodPost, ep, form, &res); err != nil {
		return "", time.Time{}, fmt.Errorf("token endpoint: %w", err)
	}
	if res.AccessToken == "" {
		return "", time.Time{}, errors.New("token endpoint: no access_token")
	}
	return res.AccessToken, start.Add(time.Duration(res.ExpiresIn)*time.Second - tokenMargin), nil
}

// do makes one call to the identity provider. A call that runs out of its own
// time limit fails with ErrTimeout.
func (s *tokenSource) do(ctx context.Context, method, u string, form url.Values, dst any) error {
	cctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	err := s.roundTrip(cctx, method, u, form, dst)
	if err != nil && ctx.Err() == nil && errors.Is(cctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%w: %w", ErrTimeout, err)
	}
	return err
}

func (s *tokenSource) roundTrip(ctx context.Context, method, u string, form url.Values, dst any) error {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		// client_secret_basic: both are form encoded before the base64
		// (RFC 6749 section 2.3.1).
		req.SetBasicAuth(url.QueryEscape(s.clientID), url.QueryEscape(s.secret))
	}
	setRequestID(req)
	resp, err := s.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s %s: status %d", method, u, resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(dst)
}
