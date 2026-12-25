package testutil

import (
	"testing"

	"github.com/team6083/part-numbers/internal/config"
)

// Audience is the audience used by test tokens and the test configuration.
const Audience = "part-numbers-api"

// AdminRole is the realm role that makes a caller server admin in the test
// configuration.
const AdminRole = "pn-admin"

// Config builds a valid configuration through config.Load, so the test
// configuration goes through the same validation as production. Overrides are
// environment-variable names and values and replace the defaults; an empty
// value removes a default.
func Config(tb testing.TB, issuerURL string, overrides map[string]string) *config.Config {
	tb.Helper()
	env := map[string]string{
		"MONGO_URI":     "mongodb://localhost:27017/pn_test",
		"OIDC_ISSUER":   issuerURL,
		"OIDC_AUDIENCE": Audience,
		"ADMIN_ROLES":   AdminRole,
		// 32 zero bytes
		"SHARE_LINK_KEY": "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",
	}
	for k, v := range overrides {
		env[k] = v
	}
	cfg, err := config.Load(func(k string) string { return env[k] })
	if err != nil {
		tb.Fatalf("test config: %v", err)
	}
	return cfg
}
