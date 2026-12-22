package auth

import (
	"log/slog"
	"net/http"
)

// Authenticator authenticates HTTP requests: it verifies the bearer token and
// records the caller's profile. It implements api.Authenticator.
type Authenticator struct {
	Verifier *Verifier
	Users    *Users // optional; nil skips profile upserts
	Logger   *slog.Logger
}

// Authenticate returns (nil, nil) for a request without an Authorization
// header (anonymous). A present but bad token, a caller without an allowed
// role, or an unreachable IdP yields an *Error; map it with AsAPIError.
func (a *Authenticator) Authenticate(r *http.Request) (*Principal, error) {
	raw, present, err := bearerToken(r)
	if err != nil {
		return nil, err
	}
	if !present {
		return nil, nil
	}
	p, err := a.Verifier.Verify(r.Context(), raw)
	if err != nil {
		return nil, err
	}
	if a.Users != nil {
		if err := a.Users.Touch(r.Context(), p); err != nil {
			// The profile only feeds user search; do not fail the request.
			l := a.Logger
			if l == nil {
				l = slog.Default()
			}
			l.Warn("user profile upsert failed", slog.String("error", err.Error()))
		}
	}
	return p, nil
}
