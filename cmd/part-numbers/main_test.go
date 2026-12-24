package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// The test binary doubles as the program: with PN_TEST_RUN_MAIN=1 it runs
// main() instead of the tests, so the real process exit status can be checked.
func TestMain(m *testing.M) {
	if os.Getenv("PN_TEST_RUN_MAIN") == "1" {
		main()
		return
	}
	os.Exit(m.Run())
}

func runMain(t *testing.T, env ...string) (int, string) {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append([]string{"PN_TEST_RUN_MAIN=1", "PATH=" + os.Getenv("PATH")}, env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), stderr.String()
	}
	if err != nil {
		t.Fatal(err)
	}
	return 0, stderr.String()
}

func TestPlatformModeNotStandaloneExitsOne(t *testing.T) {
	base := []string{
		"MONGO_URI=mongodb://127.0.0.1:1/pn",
		"OIDC_ISSUER=https://idp.example.test/realms/x",
		"OIDC_AUDIENCE=part-numbers-api",
		"ADMIN_ROLES=pn-admin",
	}
	code, stderr := runMain(t, append(base, "PLATFORM_MODE=integrated")...)
	if code != 1 || !strings.Contains(stderr, "PLATFORM_MODE") {
		t.Fatalf("exit %d, stderr %q; want exit 1 naming PLATFORM_MODE", code, stderr)
	}
}

func TestPartbookWithoutClientIDExitsOne(t *testing.T) {
	code, stderr := runMain(t,
		"MONGO_URI=mongodb://127.0.0.1:1/pn",
		"OIDC_ISSUER=https://idp.example.test/realms/x",
		"OIDC_AUDIENCE=part-numbers-api",
		"ADMIN_ROLES=pn-admin",
		"PARTBOOK_BASE_URL=https://partbook.example.test/api/v1",
		"OIDC_SERVICE_CLIENT_SECRET=x",
	)
	if code != 1 || !strings.Contains(stderr, "OIDC_SERVICE_CLIENT_ID") {
		t.Fatalf("exit %d, stderr %q; want exit 1 naming OIDC_SERVICE_CLIENT_ID", code, stderr)
	}
}
