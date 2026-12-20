package metrics

import (
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestNewRegistersCollectors(t *testing.T) {
	m := New()
	m.ItemsCreated.WithLabelValues("part").Inc()
	m.HTTPRequests.WithLabelValues("/x", "GET", "200").Inc()
	m.HTTPDuration.WithLabelValues("/x", "GET").Observe(0.1)

	if got := testutil.ToFloat64(m.ItemsCreated.WithLabelValues("part")); got != 1 {
		t.Fatalf("items created = %v", got)
	}
	fams, err := m.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, f := range fams {
		have[f.GetName()] = true
	}
	for _, n := range []string{"part_numbers_http_requests_total", "part_numbers_http_request_duration_seconds",
		"part_numbers_items_created_total", "go_goroutines"} {
		if !have[n] {
			t.Errorf("missing %s", n)
		}
	}
	hasProcess := false
	for n := range have {
		if strings.HasPrefix(n, "process_") {
			hasProcess = true
		}
	}
	if !hasProcess {
		t.Error("no process collector")
	}
}
