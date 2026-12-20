package api_test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/team6083/part-numbers/server/internal/api"
	"github.com/team6083/part-numbers/server/internal/metrics"
)

func TestEmptyRouterAnswersJSON404(t *testing.T) {
	h := api.NewRouter(api.Deps{
		Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)), Metrics: metrics.New(), Version: "dev", Commit: "unknown",
	})
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/v1/anything", nil))
	if rr.Code != 404 || rr.Header().Get("X-App-Version") != "dev" {
		t.Fatalf("%d %v", rr.Code, rr.Header())
	}
}
