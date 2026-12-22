package ops

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/team6083/part-numbers/internal/metrics"
)

type fakePinger struct{ err error }

func (f *fakePinger) Ping(context.Context) error { return f.err }

func newOps(p Pinger) (*Ops, *bytes.Buffer, *metrics.Metrics) {
	var buf bytes.Buffer
	m := metrics.New()
	return New(p, m.Registry, slog.New(slog.NewJSONHandler(&buf, nil)), "v", "c"), &buf, m
}

func get(h http.Handler, path string) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest("GET", path, nil))
	return rr
}

func TestHealthzReadyzMetrics(t *testing.T) {
	p := &fakePinger{}
	o, buf, _ := newOps(p)
	h := o.Handler()

	if rr := get(h, "/healthz"); rr.Code != 200 {
		t.Fatalf("healthz %d", rr.Code)
	}
	if rr := get(h, "/readyz"); rr.Code != 200 {
		t.Fatalf("readyz %d", rr.Code)
	}
	if buf.Len() != 0 {
		t.Fatalf("successful health checks were logged: %s", buf.String())
	}
	rr := get(h, "/metrics")
	if rr.Code != 200 || !strings.Contains(rr.Body.String(), "go_goroutines") ||
		!strings.Contains(rr.Body.String(), "part_numbers_items_created_total") {
		t.Fatalf("metrics %d", rr.Code)
	}

	p.err = errors.New("mongo down")
	if rr := get(h, "/readyz"); rr.Code != 503 {
		t.Fatalf("readyz with dead mongo = %d", rr.Code)
	}
	if rr := get(h, "/healthz"); rr.Code != 200 {
		t.Fatal("healthz must not depend on mongo")
	}
	p.err = nil
	o.SetShuttingDown()
	if rr := get(h, "/readyz"); rr.Code != 503 {
		t.Fatalf("readyz after SIGTERM = %d", rr.Code)
	}
	if rr := get(h, "/healthz"); rr.Code != 200 {
		t.Fatal("healthz after SIGTERM")
	}
	// Not-ready answers are expected: never logged at error level.
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if strings.Contains(line, `"msg":"http_request"`) && strings.Contains(line, `"level":"ERROR"`) {
			t.Fatalf("readyz 503 logged at ERROR: %s", line)
		}
	}
	if !strings.Contains(buf.String(), `"status":503`) {
		t.Fatalf("readyz 503 not logged at all: %s", buf.String())
	}
}

func TestRunGracefulShutdown(t *testing.T) {
	o, _, _ := newOps(&fakePinger{})
	started := make(chan struct{})
	release := make(chan struct{})
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			close(started)
			<-release
		}
		_, _ = io.WriteString(w, "done")
	})
	addrs := make(chan [2]string, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, RunConfig{
			Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)), API: api, APIAddr: "127.0.0.1:0",
			Ops: o, OpsAddr: "127.0.0.1:0", DrainDelay: 300 * time.Millisecond, ShutdownTimeout: 5 * time.Second,
			OnListen: func(a, b string) { addrs <- [2]string{a, b} },
		})
	}()
	a := <-addrs
	apiURL, opsURL := "http://"+a[0], "http://"+a[1]

	if resp, err := http.Get(opsURL + "/readyz"); err != nil || resp.StatusCode != 200 {
		t.Fatalf("readyz before shutdown: %v %v", resp, err)
	}
	// Start a slow in-flight request, then "send SIGTERM".
	slowDone := make(chan string, 1)
	go func() {
		resp, err := http.Get(apiURL + "/slow")
		if err != nil {
			slowDone <- err.Error()
			return
		}
		b, _ := io.ReadAll(resp.Body)
		slowDone <- string(b)
	}()
	<-started
	cancel()

	// During the drain window readyz is 503 while the API still accepts requests.
	time.Sleep(100 * time.Millisecond)
	if resp, err := http.Get(opsURL + "/readyz"); err != nil || resp.StatusCode != 503 {
		t.Fatalf("readyz during drain: %v %v", resp, err)
	}
	if resp, err := http.Get(apiURL + "/fast"); err != nil || resp.StatusCode != 200 {
		t.Fatalf("api should still serve during drain: %v %v", resp, err)
	}
	time.Sleep(400 * time.Millisecond) // drain over, Shutdown now waiting for /slow
	close(release)
	if got := <-slowDone; got != "done" {
		t.Fatalf("in-flight request was cut: %q", got)
	}
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func TestRunListenErrorIsReturned(t *testing.T) {
	err := Run(context.Background(), RunConfig{
		Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)), API: http.NotFoundHandler(), APIAddr: "256.0.0.1:1",
	})
	if err == nil {
		t.Fatal("expected listen error")
	}
}
