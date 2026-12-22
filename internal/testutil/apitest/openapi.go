package apitest

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/pb33f/libopenapi"
	validator "github.com/pb33f/libopenapi-validator"
	verr "github.com/pb33f/libopenapi-validator/errors"
	"github.com/pb33f/libopenapi-validator/helpers"
)

var (
	specOnce sync.Once
	specVal  validator.Validator
	specErr  error
	specMu   sync.Mutex // the validator is not documented as concurrency-safe
)

func loadSpec() (validator.Validator, error) {
	specOnce.Do(func() {
		raw, err := specBytes()
		if err != nil {
			specErr = err
			return
		}
		doc, err := libopenapi.NewDocument(raw)
		if err != nil {
			specErr = fmt.Errorf("parse openapi.yaml: %w", err)
			return
		}
		v, errs := validator.NewValidator(doc)
		if len(errs) > 0 {
			specErr = fmt.Errorf("build validator: %v", errs)
			return
		}
		if ok, verrs := v.ValidateDocument(); !ok {
			var b strings.Builder
			for _, e := range verrs {
				b.WriteString("\n  " + e.Message + ": " + e.Reason)
			}
			specErr = fmt.Errorf("openapi.yaml is not a valid OpenAPI document:%s", b.String())
			return
		}
		specVal = v
	})
	return specVal, specErr
}

func specBytes() ([]byte, error) {
	_, file, _, _ := runtime.Caller(0)
	return os.ReadFile(filepath.Join(filepath.Dir(file), "..", "..", "..", "api", "openapi.yaml"))
}

// validate checks req (and resp, when non-nil) against api/openapi.yaml and
// reports every problem with t.Errorf. A nil resp validates the request only.
func validate(t testing.TB, req *http.Request, resp *http.Response) {
	t.Helper()
	v, err := loadSpec()
	if err != nil {
		t.Errorf("openapi: %v", err)
		return
	}
	specMu.Lock()
	defer specMu.Unlock()
	var list []*verr.ValidationError
	if resp == nil {
		_, list = v.ValidateHttpRequestSync(req)
	} else {
		_, list = v.ValidateHttpResponse(req, resp)
	}
	var errs []string
	for _, e := range list {
		// A call without a token deliberately exercises the 401 and
		// anonymous-read paths; the tests assert the answer itself.
		if e.ValidationType == helpers.SecurityValidation && req.Header.Get("Authorization") == "" {
			continue
		}
		errs = append(errs, fmt.Sprintf("%s: %s (%s)", e.Message, e.Reason, e.HowToFix))
	}
	if len(errs) > 0 {
		what := "request"
		if resp != nil {
			what = fmt.Sprintf("response (%d)", resp.StatusCode)
		}
		t.Errorf("openapi %s violation for %s %s:\n  %s", what, req.Method, req.URL.Path, strings.Join(errs, "\n  "))
	}
}
