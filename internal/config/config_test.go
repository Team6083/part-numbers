package config

import (
	"log/slog"
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func valid() map[string]string {
	return map[string]string{
		"MONGO_URI":     "mongodb://u:s3cret@h1:27017,h2:27017/pn?replicaSet=rs0",
		"OIDC_ISSUER":   "https://kc.example.com/realms/x",
		"OIDC_AUDIENCE": "part-numbers-api",
		"ADMIN_ROLES":   "pn-admin, portal:admin",
	}
}

func TestLoadDefaults(t *testing.T) {
	c, err := Load(env(valid()))
	if err != nil {
		t.Fatal(err)
	}
	if c.ListenAddr != ":8080" || c.MetricsListenAddr != ":9090" || c.LogLevel != slog.LevelInfo ||
		c.ShutdownTimeout != 30*time.Second || c.OIDCClockSkew != 60*time.Second ||
		c.OIDCGroupsClaim != "groups" || c.AllowedRoles != nil || c.PublicProjectsEnabled || c.ShareLinksEnabled ||
		c.PlatformMode != "standalone" || len(c.CORSAllowedOrigins) != 0 || !c.MetricsEnabled() {
		t.Fatalf("unexpected defaults: %+v", c)
	}
	if c.MongoDatabase != "pn" {
		t.Fatalf("database = %q", c.MongoDatabase)
	}
	if len(c.AdminRoles.Realm) != 1 || c.AdminRoles.Realm[0] != "pn-admin" ||
		len(c.AdminRoles.Client) != 1 || c.AdminRoles.Client[0] != (ClientRole{"portal", "admin"}) {
		t.Fatalf("admin roles = %+v", c.AdminRoles)
	}
}

func TestLoadOverrides(t *testing.T) {
	m := valid()
	m["SHUTDOWN_TIMEOUT"] = "2d"
	m["OIDC_CLOCK_SKEW"] = "1m30s"
	m["LOG_LEVEL"] = "debug"
	m["PUBLIC_PROJECTS_ENABLED"] = "TRUE"
	m["SHARE_LINKS_ENABLED"] = "1"
	m["SHARE_LINK_KEY"] = strings.Repeat("A", 43) + "="
	m["METRICS_LISTEN_ADDR"] = "off"
	m["ALLOWED_ROLES"] = " a , ,b:c "
	m["CORS_ALLOWED_ORIGINS"] = "https://a.example.com, http://localhost:5173"
	m["NOT_USED"] = ""
	c, err := Load(env(m))
	if err != nil {
		t.Fatal(err)
	}
	if c.ShutdownTimeout != 48*time.Hour || c.OIDCClockSkew != 90*time.Second || c.LogLevel != slog.LevelDebug ||
		!c.PublicProjectsEnabled || !c.ShareLinksEnabled || c.MetricsEnabled() {
		t.Fatalf("%+v", c)
	}
	if c.AllowedRoles == nil || len(c.AllowedRoles.Realm) != 1 || len(c.AllowedRoles.Client) != 1 {
		t.Fatalf("allowed = %+v", c.AllowedRoles)
	}
	if len(c.CORSAllowedOrigins) != 2 {
		t.Fatalf("cors = %v", c.CORSAllowedOrigins)
	}
}

func TestEmptyMeansUnset(t *testing.T) {
	m := valid()
	m["LISTEN_ADDR"] = "  "
	m["ALLOWED_ROLES"] = ""
	c, err := Load(env(m))
	if err != nil || c.ListenAddr != ":8080" || c.AllowedRoles != nil {
		t.Fatalf("%v %+v", err, c)
	}
}

func TestAllErrorsCollected(t *testing.T) {
	m := map[string]string{
		"LOG_LEVEL":               "trace",
		"SHUTDOWN_TIMEOUT":        "soon",
		"OIDC_CLOCK_SKEW":         "-1s",
		"PUBLIC_PROJECTS_ENABLED": "maybe",
		"SHARE_LINKS_ENABLED":     "sometimes",
		"PLATFORM_MODE":           "integrated",
		"CORS_ALLOWED_ORIGINS":    "https://*.example.com,https://ok.example.com/path",
		"ALLOWED_ROLES":           "x:",
		"OIDC_ISSUER":             "ftp://x",
		"PARTBOOK_BASE_URL":       "partbook.example.com/api/v1",
		"PARTBOOK_TIMEOUT":        "0s",
	}
	_, err := Load(env(m))
	ce, ok := err.(*Error)
	if !ok {
		t.Fatalf("err = %v", err)
	}
	for _, want := range []string{"MONGO_URI is required", "OIDC_AUDIENCE is required", "ADMIN_ROLES is required",
		"LOG_LEVEL", "SHUTDOWN_TIMEOUT", "OIDC_CLOCK_SKEW", "PUBLIC_PROJECTS_ENABLED", "SHARE_LINKS_ENABLED", "PLATFORM_MODE",
		"wildcards", "not an origin", "ALLOWED_ROLES", "OIDC_ISSUER", "PARTBOOK_BASE_URL", "OIDC_SERVICE_CLIENT_ID",
		"OIDC_SERVICE_CLIENT_SECRET", "PARTBOOK_TIMEOUT"} {
		found := false
		for _, p := range ce.Problems {
			if strings.Contains(p, want) {
				found = true
			}
		}
		if !found {
			t.Errorf("missing problem %q in %v", want, ce.Problems)
		}
	}
}

func TestPlatformModeIntegratedRejected(t *testing.T) {
	m := valid()
	m["PLATFORM_MODE"] = "integrated"
	_, err := Load(env(m))
	if err == nil || !strings.Contains(err.Error(), "PLATFORM_MODE") {
		t.Fatalf("err = %v", err)
	}
}

func TestMongoURIValidation(t *testing.T) {
	for _, uri := range []string{"http://x/db", "mongodb://host", "mongodb://host/"} {
		m := valid()
		m["MONGO_URI"] = uri
		if _, err := Load(env(m)); err == nil {
			t.Errorf("%q accepted", uri)
		}
	}
	m := valid()
	m["MONGO_URI"] = "mongodb+srv://u:p@cluster.example.net/mydb"
	c, err := Load(env(m))
	if err != nil || c.MongoDatabase != "mydb" {
		t.Fatalf("%v %+v", err, c)
	}
}

func TestMaskedAttrs(t *testing.T) {
	c, err := Load(env(valid()))
	if err != nil {
		t.Fatal(err)
	}
	var sb strings.Builder
	for _, a := range c.Attrs() {
		sb.WriteString(a.Key + "=" + a.Value.String() + "\n")
	}
	out := sb.String()
	if strings.Contains(out, "s3cret") || !strings.Contains(out, "u:xxxxx@h1") {
		t.Fatalf("password not masked:\n%s", out)
	}
	if !strings.Contains(out, "SHARE_LINKS_ENABLED=false") {
		t.Fatalf("SHARE_LINKS_ENABLED not logged:\n%s", out)
	}
	if got := MaskURI("mongodb://host/db"); got != "mongodb://host/db" {
		t.Fatalf("mask changed a URI without credentials: %s", got)
	}
}

func TestPartbookSettings(t *testing.T) {
	c, err := Load(env(valid()))
	if err != nil || c.PartbookBaseURL != "" || c.PartbookTimeout != 5*time.Second {
		t.Fatalf("%v %+v", err, c)
	}
	m := valid()
	m["PARTBOOK_BASE_URL"] = "https://partbook.example.com"
	m["OIDC_SERVICE_CLIENT_SECRET"] = "hush-hush"
	if _, err := Load(env(m)); err == nil || !strings.Contains(err.Error(), "OIDC_SERVICE_CLIENT_ID is required") ||
		strings.Contains(err.Error(), "hush-hush") {
		t.Fatalf("err = %v", err)
	}
	m["OIDC_SERVICE_CLIENT_ID"] = "part-numbers-svc"
	m["PARTBOOK_TIMEOUT"] = "2s"
	c, err = Load(env(m))
	if err != nil || c.PartbookTimeout != 2*time.Second || c.ServiceClientSecret != "hush-hush" {
		t.Fatalf("%v %+v", err, c)
	}
	attrs := func(c *Config) string {
		var sb strings.Builder
		for _, a := range c.Attrs() {
			sb.WriteString(a.Key + "=" + a.Value.String() + "\n")
		}
		return sb.String()
	}
	if out := attrs(c); strings.Contains(out, "hush-hush") || !strings.Contains(out, "OIDC_SERVICE_CLIENT_SECRET=set") {
		t.Fatalf("secret not masked:\n%s", out)
	}
	c, err = Load(env(valid()))
	if err != nil || !strings.Contains(attrs(c), "OIDC_SERVICE_CLIENT_SECRET=unset") {
		t.Fatalf("%v", err)
	}
}

func TestShareLinkKey(t *testing.T) {
	m := valid()
	m["SHARE_LINKS_ENABLED"] = "true"
	if _, err := Load(env(m)); err == nil || !strings.Contains(err.Error(), "SHARE_LINK_KEY is required") {
		t.Fatalf("err = %v", err)
	}
	// A bad key stops startup also while share links are off.
	m["SHARE_LINKS_ENABLED"] = "false"
	for _, bad := range []string{"hush-hush", "aHVzaC1odXNo", strings.Repeat("A", 43)} {
		m["SHARE_LINK_KEY"] = bad
		if _, err := Load(env(m)); err == nil || !strings.Contains(err.Error(), "SHARE_LINK_KEY must be") ||
			strings.Contains(err.Error(), bad) {
			t.Errorf("%q: %v", bad, err)
		}
	}
	key := "c2VjcmV0LXNlY3JldC1zZWNyZXQtc2VjcmV0LTMyYnk="
	m["SHARE_LINK_KEY"] = key
	c, err := Load(env(m))
	if err != nil || len(c.ShareLinkKey) != 32 {
		t.Fatalf("%v", err)
	}
	for _, a := range c.Attrs() {
		v := a.Value.String()
		if strings.Contains(v, key) || strings.Contains(v, string(c.ShareLinkKey)) || (a.Key == "SHARE_LINK_KEY" && v != "set") {
			t.Fatalf("%s=%s", a.Key, v)
		}
	}
}

func TestPartbookBaseURLIsTheRoot(t *testing.T) {
	m := valid()
	m["OIDC_SERVICE_CLIENT_ID"] = "part-numbers-svc"
	m["OIDC_SERVICE_CLIENT_SECRET"] = "x"
	for _, u := range []string{"https://p.example.com/", "http://p.example.com:8080/partbook"} {
		m["PARTBOOK_BASE_URL"] = u
		if _, err := Load(env(m)); err != nil {
			t.Errorf("%s: %v", u, err)
		}
	}
	for _, u := range []string{"https://p.example.com/api/v1", "https://p.example.com/partbook/api/v1/"} {
		m["PARTBOOK_BASE_URL"] = u
		if _, err := Load(env(m)); err == nil || !strings.Contains(err.Error(), "without /api/v1") {
			t.Errorf("%s: %v", u, err)
		}
	}
}

func TestParseDuration(t *testing.T) {
	cases := map[string]time.Duration{"30s": 30 * time.Second, "90d": 90 * 24 * time.Hour, "1d12h": 36 * time.Hour, "1.5d": 36 * time.Hour}
	for in, want := range cases {
		got, err := ParseDuration(in)
		if err != nil || got != want {
			t.Errorf("%s: %v %v", in, got, err)
		}
	}
	if _, err := ParseDuration("xd"); err == nil {
		t.Error("xd accepted")
	}
}

func TestParseRoleList(t *testing.T) {
	r, err := ParseRoleList("a, b:c:d ,,e")
	if err != nil || len(r.Realm) != 2 || r.Client[0] != (ClientRole{"b", "c:d"}) {
		t.Fatalf("%v %+v", err, r)
	}
	if r.String() != "a,e,b:c:d" {
		t.Fatalf("string = %s", r.String())
	}
	if _, err := ParseRoleList(":x"); err == nil {
		t.Error(":x accepted")
	}
}
