package api_test

import (
	"flag"
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/team6083/part-numbers/internal/api"
	"github.com/team6083/part-numbers/internal/testutil/apitest"
)

// TestOpenAPIMatchesRoutes fails when an operation in api/openapi.yaml has no
// registered route, or a registered route has no operation.
func TestOpenAPIMatchesRoutes(t *testing.T) {
	ops, err := apitest.Operations()
	if err != nil {
		t.Fatal(err)
	}
	documented := map[string]bool{}
	for _, op := range ops {
		documented[op.Key()] = true
	}
	routes := apitest.RouteKeys(api.RoutePatterns())
	registered := map[string]bool{}
	for _, r := range routes {
		registered[r] = true
		if !documented[r] {
			t.Errorf("route %q is registered but not documented in api/openapi.yaml", r)
		}
	}
	for _, op := range ops {
		if !registered[op.Key()] {
			t.Errorf("operation %q is documented in api/openapi.yaml but has no registered route", op.Key())
		}
	}
	if len(routes) == 0 {
		t.Fatal("no routes registered")
	}
}

// checkOperationCoverage runs after the whole package passed: every documented
// operation must have been called through apitest.Env.Do at least once with a
// status code its documentation lists. It is skipped when only some tests ran.
func checkOperationCoverage(code int) int {
	if code != 0 || testing.Short() {
		return code
	}
	if f := flag.Lookup("test.run"); f != nil && f.Value.String() != "" {
		return code
	}
	missing, err := apitest.UncoveredOperations()
	if err != nil {
		fmt.Fprintln(os.Stderr, "openapi coverage:", err)
		return 1
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		fmt.Fprintln(os.Stderr, "FAIL: operations in api/openapi.yaml never exercised with a documented status code:")
		for _, m := range missing {
			fmt.Fprintln(os.Stderr, "  "+m)
		}
		return 1
	}
	return code
}
