package apitest

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/pb33f/libopenapi"
)

// Operation is one method + path of api/openapi.yaml.
type Operation struct {
	Method string // upper case
	Path   string // template relative to /api/v1, e.g. "/orgs/{org}"
	Codes  []int  // documented numeric status codes
}

// Key is "METHOD /path/{param}", the form of a net/http ServeMux pattern
// without the /api/v1 prefix.
func (o Operation) Key() string { return o.Method + " " + o.Path }

var (
	covMu    sync.Mutex
	covSeen  = map[string]map[int]bool{} // operation key -> exercised statuses
	opsOnce  sync.Once
	opsList  []Operation
	opsError error
)

// Operations lists every operation documented in api/openapi.yaml, sorted by key.
func Operations() ([]Operation, error) {
	opsOnce.Do(func() {
		raw, err := specBytes()
		if err != nil {
			opsError = err
			return
		}
		doc, err := libopenapi.NewDocument(raw)
		if err != nil {
			opsError = err
			return
		}
		model, err := doc.BuildV3Model()
		if err != nil {
			opsError = err
			return
		}
		for p := model.Model.Paths.PathItems.First(); p != nil; p = p.Next() {
			for o := p.Value().GetOperations().First(); o != nil; o = o.Next() {
				op := Operation{Method: strings.ToUpper(o.Key()), Path: p.Key()}
				if o.Value().Responses != nil && o.Value().Responses.Codes != nil {
					for c := o.Value().Responses.Codes.First(); c != nil; c = c.Next() {
						if n, err := strconv.Atoi(c.Key()); err == nil {
							op.Codes = append(op.Codes, n)
						}
					}
				}
				opsList = append(opsList, op)
			}
		}
		sort.Slice(opsList, func(i, j int) bool { return opsList[i].Key() < opsList[j].Key() })
	})
	return opsList, opsError
}

// matchOperation finds the operation of method and the request path (relative
// to /api/v1, without a query).
func matchOperation(method, path string) (Operation, bool) {
	ops, err := Operations()
	if err != nil {
		return Operation{}, false
	}
	segs := strings.Split(path, "/")
	for _, op := range ops {
		if op.Method != method {
			continue
		}
		tmpl := strings.Split(op.Path, "/")
		if len(tmpl) != len(segs) {
			continue
		}
		ok := true
		for i := range tmpl {
			if strings.HasPrefix(tmpl[i], "{") && strings.HasSuffix(tmpl[i], "}") {
				ok = segs[i] != ""
			} else {
				ok = tmpl[i] == segs[i]
			}
			if !ok {
				break
			}
		}
		if ok {
			return op, true
		}
	}
	return Operation{}, false
}

// record notes that Do got status for method and path (path may carry a query).
func record(method, path string, status int) {
	path, _, _ = strings.Cut(path, "?")
	op, ok := matchOperation(method, path)
	if !ok {
		return
	}
	covMu.Lock()
	defer covMu.Unlock()
	if covSeen[op.Key()] == nil {
		covSeen[op.Key()] = map[int]bool{}
	}
	covSeen[op.Key()][status] = true
}

// UncoveredOperations lists the documented operations that no call through Do
// has exercised so far with one of the status codes the operation documents.
func UncoveredOperations() ([]string, error) {
	ops, err := Operations()
	if err != nil {
		return nil, err
	}
	covMu.Lock()
	defer covMu.Unlock()
	var out []string
	for _, op := range ops {
		hit := false
		for _, c := range op.Codes {
			if covSeen[op.Key()][c] {
				hit = true
				break
			}
		}
		if !hit {
			out = append(out, fmt.Sprintf("%s (documented %v)", op.Key(), op.Codes))
		}
	}
	return out, nil
}

// RouteKeys converts net/http ServeMux patterns of the form
// "GET /api/v1/orgs/{org}" into operation keys ("GET /orgs/{org}").
func RouteKeys(patterns []string) []string {
	out := make([]string, 0, len(patterns))
	for _, p := range patterns {
		out = append(out, strings.Replace(p, " /api/v1", " ", 1))
	}
	return out
}
