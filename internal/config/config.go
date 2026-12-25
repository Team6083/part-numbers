// Package config parses and validates the environment-variable configuration
// described in docs/configuration.md.
package config

import (
	"encoding/base64"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Config is the validated, effective configuration.
type Config struct {
	ListenAddr        string
	MetricsListenAddr string // "off" disables the ops server
	LogLevel          slog.Level
	logLevelName      string
	ShutdownTimeout   time.Duration

	MongoURI      string
	MongoDatabase string // taken from the path of MongoURI

	OIDCIssuer      string
	OIDCAudience    string
	OIDCClockSkew   time.Duration
	OIDCGroupsClaim string

	// PartbookBaseURL is empty when partbook is not configured.
	PartbookBaseURL     string
	ServiceClientID     string
	ServiceClientSecret string // secret: never log it
	PartbookTimeout     time.Duration

	// AllowedRoles is nil when ALLOWED_ROLES is unset (no restriction).
	AllowedRoles *RoleList
	AdminRoles   RoleList

	PublicProjectsEnabled bool
	// ShareLinksEnabled allows public links to single BOM releases.
	ShareLinksEnabled bool
	// ShareLinkKey is the 32-byte AES key that encrypts stored share link
	// tokens; nil when unset.
	ShareLinkKey       []byte // secret: never log it
	PlatformMode       string
	CORSAllowedOrigins []string
}

// MetricsEnabled reports whether the ops server should run.
func (c *Config) MetricsEnabled() bool { return c.MetricsListenAddr != "off" }

// Error carries every configuration problem found at startup.
type Error struct {
	Problems []string
}

func (e *Error) Error() string {
	return "invalid configuration:\n  - " + strings.Join(e.Problems, "\n  - ")
}

// Load reads the configuration through getenv (usually os.Getenv). An empty
// value counts as unset. All problems are collected and returned together as
// an *Error.
func Load(getenv func(string) string) (*Config, error) {
	l := &loader{getenv: getenv}
	c := &Config{}

	c.ListenAddr = l.str("LISTEN_ADDR", ":8080")
	c.MetricsListenAddr = l.str("METRICS_LISTEN_ADDR", ":9090")
	c.logLevelName = l.str("LOG_LEVEL", "info")
	switch c.logLevelName {
	case "debug":
		c.LogLevel = slog.LevelDebug
	case "info":
		c.LogLevel = slog.LevelInfo
	case "warn":
		c.LogLevel = slog.LevelWarn
	case "error":
		c.LogLevel = slog.LevelError
	default:
		l.fail("LOG_LEVEL must be one of debug, info, warn, error (got %q)", c.logLevelName)
	}
	c.ShutdownTimeout = l.duration("SHUTDOWN_TIMEOUT", 30*time.Second, true)

	c.MongoURI = l.required("MONGO_URI")
	if c.MongoURI != "" {
		m := mongoDBRe.FindStringSubmatch(c.MongoURI)
		switch {
		case !strings.HasPrefix(c.MongoURI, "mongodb://") && !strings.HasPrefix(c.MongoURI, "mongodb+srv://"):
			l.fail("MONGO_URI must start with mongodb:// or mongodb+srv://")
		case m == nil:
			l.fail("MONGO_URI must name the database in its path (mongodb://host/<database>)")
		default:
			c.MongoDatabase, _ = url.PathUnescape(m[1])
		}
	}

	c.OIDCIssuer = l.required("OIDC_ISSUER")
	if c.OIDCIssuer != "" {
		if u, err := url.Parse(c.OIDCIssuer); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			l.fail("OIDC_ISSUER must be an http(s) URL")
		}
	}
	c.OIDCAudience = l.required("OIDC_AUDIENCE")
	c.OIDCClockSkew = l.duration("OIDC_CLOCK_SKEW", 60*time.Second, false)
	c.OIDCGroupsClaim = l.str("OIDC_GROUPS_CLAIM", "groups")

	c.PartbookBaseURL = l.str("PARTBOOK_BASE_URL", "")
	c.ServiceClientID = l.str("OIDC_SERVICE_CLIENT_ID", "")
	c.ServiceClientSecret = l.str("OIDC_SERVICE_CLIENT_SECRET", "")
	if c.PartbookBaseURL != "" {
		u, err := url.Parse(c.PartbookBaseURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
			u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
			l.fail("PARTBOOK_BASE_URL must be an http(s) URL without credentials, query or fragment")
		} else if strings.HasSuffix(strings.TrimRight(u.Path, "/"), "/api/v1") {
			l.fail("PARTBOOK_BASE_URL must be the root URL of partbook, without /api/v1")
		}
		if c.ServiceClientID == "" {
			l.fail("OIDC_SERVICE_CLIENT_ID is required when PARTBOOK_BASE_URL is set")
		}
		if c.ServiceClientSecret == "" {
			l.fail("OIDC_SERVICE_CLIENT_SECRET is required when PARTBOOK_BASE_URL is set")
		}
	}
	c.PartbookTimeout = l.duration("PARTBOOK_TIMEOUT", 5*time.Second, true)

	if v := l.str("ALLOWED_ROLES", ""); v != "" {
		rl, err := ParseRoleList(v)
		if err != nil {
			l.fail("ALLOWED_ROLES: %v", err)
		}
		c.AllowedRoles = &rl
	}
	if v := l.required("ADMIN_ROLES"); v != "" {
		rl, err := ParseRoleList(v)
		switch {
		case err != nil:
			l.fail("ADMIN_ROLES: %v", err)
		case rl.Empty():
			l.fail("ADMIN_ROLES must list at least one role")
		default:
			c.AdminRoles = rl
		}
	}

	c.PublicProjectsEnabled = l.boolean("PUBLIC_PROJECTS_ENABLED", false)
	c.ShareLinksEnabled = l.boolean("SHARE_LINKS_ENABLED", false)
	if v := l.str("SHARE_LINK_KEY", ""); v != "" {
		// The problem must not quote the value or the decoding error.
		key, err := base64.StdEncoding.DecodeString(v)
		if err != nil || len(key) != 32 {
			l.fail("SHARE_LINK_KEY must be 32 bytes in standard base64")
		} else {
			c.ShareLinkKey = key
		}
	} else if c.ShareLinksEnabled {
		l.fail("SHARE_LINK_KEY is required when SHARE_LINKS_ENABLED is true")
	}
	c.PlatformMode = l.str("PLATFORM_MODE", "standalone")
	if c.PlatformMode != "standalone" {
		l.fail("PLATFORM_MODE must be \"standalone\" (got %q); integrated mode is not supported yet", c.PlatformMode)
	}

	for _, o := range splitList(l.str("CORS_ALLOWED_ORIGINS", "")) {
		if err := validateOrigin(o); err != nil {
			l.fail("CORS_ALLOWED_ORIGINS: %v", err)
			continue
		}
		c.CORSAllowedOrigins = append(c.CORSAllowedOrigins, o)
	}

	if len(l.problems) > 0 {
		return nil, &Error{Problems: l.problems}
	}
	return c, nil
}

var mongoDBRe = regexp.MustCompile(`^mongodb(?:\+srv)?://[^/?]+/([^/?]+)`)

// Attrs returns the effective configuration as log attributes with secrets
// masked: passwords in MONGO_URI are replaced, no secret value is printed.
func (c *Config) Attrs() []slog.Attr {
	roles := func(r *RoleList) string {
		if r == nil {
			return "unrestricted"
		}
		return r.String()
	}
	secret := func(s string) string {
		if s == "" {
			return "unset"
		}
		return "set"
	}
	return []slog.Attr{
		slog.String("LISTEN_ADDR", c.ListenAddr),
		slog.String("METRICS_LISTEN_ADDR", c.MetricsListenAddr),
		slog.String("LOG_LEVEL", c.logLevelName),
		slog.String("SHUTDOWN_TIMEOUT", c.ShutdownTimeout.String()),
		slog.String("MONGO_URI", MaskURI(c.MongoURI)),
		slog.String("OIDC_ISSUER", c.OIDCIssuer),
		slog.String("OIDC_AUDIENCE", c.OIDCAudience),
		slog.String("OIDC_CLOCK_SKEW", c.OIDCClockSkew.String()),
		slog.String("OIDC_GROUPS_CLAIM", c.OIDCGroupsClaim),
		slog.String("PARTBOOK_BASE_URL", MaskURI(c.PartbookBaseURL)),
		slog.String("OIDC_SERVICE_CLIENT_ID", c.ServiceClientID),
		slog.String("OIDC_SERVICE_CLIENT_SECRET", secret(c.ServiceClientSecret)),
		slog.String("PARTBOOK_TIMEOUT", c.PartbookTimeout.String()),
		slog.String("ALLOWED_ROLES", roles(c.AllowedRoles)),
		slog.String("ADMIN_ROLES", c.AdminRoles.String()),
		slog.Bool("PUBLIC_PROJECTS_ENABLED", c.PublicProjectsEnabled),
		slog.Bool("SHARE_LINKS_ENABLED", c.ShareLinksEnabled),
		slog.String("SHARE_LINK_KEY", secret(string(c.ShareLinkKey))),
		slog.String("PLATFORM_MODE", c.PlatformMode),
		slog.String("CORS_ALLOWED_ORIGINS", strings.Join(c.CORSAllowedOrigins, ",")),
	}
}

var uriPasswordRe = regexp.MustCompile(`(://[^:/@?]*:)[^@/?]*@`)

// MaskURI hides the password of a connection string.
func MaskURI(uri string) string {
	return uriPasswordRe.ReplaceAllString(uri, "${1}xxxxx@")
}

type loader struct {
	getenv   func(string) string
	problems []string
}

func (l *loader) fail(format string, args ...any) {
	l.problems = append(l.problems, fmt.Sprintf(format, args...))
}

func (l *loader) str(name, def string) string {
	if v := strings.TrimSpace(l.getenv(name)); v != "" {
		return v
	}
	return def
}

func (l *loader) required(name string) string {
	v := l.str(name, "")
	if v == "" {
		l.fail("%s is required", name)
	}
	return v
}

func (l *loader) boolean(name string, def bool) bool {
	v := l.str(name, "")
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		l.fail("%s must be a boolean accepted by strconv.ParseBool (got %q)", name, v)
		return def
	}
	return b
}

func (l *loader) duration(name string, def time.Duration, positive bool) time.Duration {
	v := l.str(name, "")
	if v == "" {
		return def
	}
	d, err := ParseDuration(v)
	if err != nil {
		l.fail("%s: %v", name, err)
		return def
	}
	if d < 0 || (positive && d == 0) {
		l.fail("%s must be %s (got %q)", name, map[bool]string{true: "positive", false: "not negative"}[positive], v)
		return def
	}
	return d
}

var daysRe = regexp.MustCompile(`(\d+(?:\.\d+)?)d`)

// ParseDuration is time.ParseDuration plus a "d" (24 hours) unit, so "90d" and
// "1d12h" are accepted.
func ParseDuration(s string) (time.Duration, error) {
	var perr error
	conv := daysRe.ReplaceAllStringFunc(s, func(m string) string {
		f, err := strconv.ParseFloat(strings.TrimSuffix(m, "d"), 64)
		if err != nil {
			perr = err
			return m
		}
		return strconv.FormatFloat(f*24, 'f', -1, 64) + "h"
	})
	if perr != nil {
		return 0, fmt.Errorf("invalid duration %q", s)
	}
	d, err := time.ParseDuration(conv)
	if err != nil {
		return 0, fmt.Errorf("invalid duration %q (use Go syntax such as 30s, 5m, or 90d)", s)
	}
	return d, nil
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func validateOrigin(o string) error {
	if strings.Contains(o, "*") {
		return fmt.Errorf("%q: wildcards are not allowed, list exact origins", o)
	}
	u, err := url.Parse(o)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil || strings.HasSuffix(o, "/") {
		return fmt.Errorf("%q is not an origin (expected scheme://host[:port])", o)
	}
	return nil
}
