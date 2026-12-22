package apitest_test

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/team6083/part-numbers/internal/testutil"
	"github.com/team6083/part-numbers/internal/testutil/apitest"
)

func TestMain(m *testing.M) { testutil.TestMain(m) }

func TestFullHandlerEndToEnd(t *testing.T) {
	env := apitest.New(t, apitest.WithEnv(map[string]string{"CORS_ALLOWED_ORIGINS": "https://app.example.com"}))
	if err := env.Store.Ping(t.Context()); err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest("GET", env.Server.URL+"/api/v1/nope?secret=1", nil)
	req.Header.Set("Origin", "https://app.example.com")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	var e struct {
		Error struct{ Code string } `json:"error"`
	}
	if resp.StatusCode != 404 || json.Unmarshal(body, &e) != nil || e.Error.Code != "not_found" ||
		resp.Header.Get("Access-Control-Allow-Origin") != "https://app.example.com" ||
		resp.Header.Get("X-App-Version") != "test" {
		t.Fatalf("%d %s %v", resp.StatusCode, body, resp.Header)
	}
	logs := env.Logs.String()
	if !strings.Contains(logs, `"msg":"http_request"`) || strings.Contains(logs, "secret=1") {
		t.Fatalf("logs: %s", logs)
	}
}
