package testutil

import (
	"cmp"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

// PartbookAudience is the audience partbook requires of a token.
const PartbookAudience = "partbook-api"

// The service account the issuer's token endpoint knows.
const (
	ServiceClientID     = "part-numbers-svc"
	ServiceClientSecret = "test-client:secret +%" // only works when form encoded
)

// FakePart is a part of the fake partbook.
type FakePart struct {
	ID, Name, CategoryID string
	Status               string // default active
	Description, Unit    string
	Parameters           []FakeParameter
	Suppliers            []FakeSupplierPart
}

// FakeParameter is an effective parameter value of a FakePart. The fake
// derives the template id from the name.
type FakeParameter struct{ Name, Value, Unit string }

// FakeSupplierPart is a supplier part of the fake partbook.
type FakeSupplierPart struct {
	ID, CompanyID, SKU, URL, PackQuantity, PackUnit, ManufacturerPartID, Description string
	Status                                                                           string // default active
}

// FakeManufacturerPart is a manufacturer part of the fake partbook.
type FakeManufacturerPart struct {
	CompanyID, MPN       string
	Status               string // default active
	ID, URL, Description string
}

// Partbook is an in-process stand-in for the partbook API. It accepts only
// bearer tokens of the issuer whose audience is PartbookAudience.
type Partbook struct {
	// URL is the base URL to configure: the root, without /api/v1.
	URL string

	issuer *Issuer

	mu         sync.Mutex
	parts      map[string]FakePart
	categories map[string][]string // id -> ancestor ids
	catNames   map[string]string   // id -> name, where not the id itself
	mps        map[string][]FakeManufacturerPart
	companies  map[string]string
	status     int // != 0 answers every request with this status
	delay      time.Duration
	calls      map[string]int
	requestIDs []string
}

// NewPartbook starts a fake partbook trusting issuer.
func NewPartbook(tb testing.TB, issuer *Issuer) *Partbook {
	tb.Helper()
	p := &Partbook{
		issuer: issuer, parts: map[string]FakePart{}, categories: map[string][]string{},
		catNames: map[string]string{},
		mps:      map[string][]FakeManufacturerPart{}, companies: map[string]string{}, calls: map[string]int{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/parts", p.listParts)
	mux.HandleFunc("GET /api/v1/parts/{id}", p.getPart)
	mux.HandleFunc("GET /api/v1/parts/{id}/manufacturer-parts", p.getManufacturerParts)
	mux.HandleFunc("GET /api/v1/parts/{id}/supplier-parts", p.getSupplierParts)
	mux.HandleFunc("GET /api/v1/parameter-templates", p.listParameterTemplates)
	mux.HandleFunc("GET /api/v1/categories", p.listCategories)
	mux.HandleFunc("GET /api/v1/categories/{id}", p.getCategory)
	mux.HandleFunc("GET /api/v1/companies/{id}", p.getCompany)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { fakeError(w, 404, "not_found") })
	srv := httptest.NewServer(p.gate(mux))
	p.URL = srv.URL
	tb.Cleanup(srv.Close)
	return p
}

// AddCategory adds a category below the given ancestors, top-level first.
func (p *Partbook) AddCategory(id string, ancestors ...string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.categories[id] = ancestors
}

// NameCategory sets the name of a category; without it the name is the id.
func (p *Partbook) NameCategory(id, name string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.catNames[id] = name
}

// PutPart adds or replaces a part and its manufacturer parts.
func (p *Partbook) PutPart(part FakePart, mps ...FakeManufacturerPart) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.parts[part.ID], p.mps[part.ID] = part, mps
}

// DeletePart removes a part; it then answers 404.
func (p *Partbook) DeletePart(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.parts, id)
}

// AddCompany adds a company.
func (p *Partbook) AddCompany(id, name string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.companies[id] = name
}

// Fail makes every request answer status (0 restores normal answers).
func (p *Partbook) Fail(status int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.status = status
}

// Slow delays every answer by d.
func (p *Partbook) Slow(d time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.delay = d
}

// Calls counts the authorized requests to path, relative to /api/v1 and
// without a query.
func (p *Partbook) Calls(path string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls[path]
}

// RequestIDs lists the X-Request-ID of every request received, in order.
func (p *Partbook) RequestIDs() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.requestIDs)
}

func fakeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func fakeError(w http.ResponseWriter, status int, code string) {
	fakeJSON(w, status, map[string]any{"error": map[string]any{"code": code, "message": code, "details": map[string]any{}}})
}

func (p *Partbook) authorized(r *http.Request) bool {
	raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return false
	}
	tok, err := jwt.ParseSigned(raw, []jose.SignatureAlgorithm{jose.RS256})
	if err != nil {
		return false
	}
	var claims jwt.Claims
	set := p.issuer.jwks()
	if tok.Claims(&set, &claims) != nil {
		return false
	}
	return claims.Validate(jwt.Expected{
		Issuer: p.issuer.URL, AnyAudience: jwt.Audience{PartbookAudience}, Time: time.Now(),
	}) == nil
}

func (p *Partbook) gate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.requestIDs = append(p.requestIDs, r.Header.Get("X-Request-ID"))
		p.mu.Unlock()
		if !p.authorized(r) {
			fakeError(w, 401, "unauthenticated")
			return
		}
		p.mu.Lock()
		status, delay := p.status, p.delay
		p.calls[strings.TrimPrefix(r.URL.Path, "/api/v1")]++
		p.mu.Unlock()
		if delay > 0 {
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
				return
			}
		}
		if status != 0 {
			code := "internal_error"
			if status == 404 {
				code = "not_found"
			}
			fakeError(w, status, code)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// orNull is s, or null when s is empty.
func orNull(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func partJSON(part FakePart) map[string]any {
	params := []any{}
	for _, v := range part.Parameters {
		params = append(params, map[string]any{
			"templateId": "id of " + v.Name, "value": v.Value, "unit": orNull(v.Unit), "source": "own", "required": false,
		})
	}
	return map[string]any{
		"id": part.ID, "name": part.Name, "categoryId": part.CategoryID, "status": cmp.Or(part.Status, "active"),
		"version": 1, "description": part.Description, "unit": orNull(part.Unit), "parameters": []any{},
		"effectiveParameters": params,
	}
}

func (p *Partbook) listParts(w http.ResponseWriter, r *http.Request) {
	q := strings.ToLower(r.URL.Query().Get("q"))
	limit := 50
	if n, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && n > 0 {
		limit = n
	}
	p.mu.Lock()
	var found []FakePart
	for _, part := range p.parts {
		if cmp.Or(part.Status, "active") == "active" && strings.Contains(strings.ToLower(part.Name), q) {
			found = append(found, part)
		}
	}
	p.mu.Unlock()
	slices.SortFunc(found, func(a, b FakePart) int { return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.ID, b.ID)) })
	var next any
	if len(found) > limit {
		found, next = found[:limit], "more"
	}
	items := []any{}
	for _, part := range found {
		items = append(items, partJSON(part))
	}
	fakeJSON(w, 200, map[string]any{"items": items, "nextCursor": next})
}

func (p *Partbook) getPart(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	part, ok := p.parts[r.PathValue("id")]
	p.mu.Unlock()
	if !ok {
		fakeError(w, 404, "not_found")
		return
	}
	fakeJSON(w, 200, partJSON(part))
}

func (p *Partbook) getManufacturerParts(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	want := cmp.Or(r.URL.Query().Get("status"), "active")
	p.mu.Lock()
	_, ok := p.parts[id]
	mps := slices.Clone(p.mps[id])
	p.mu.Unlock()
	if !ok {
		fakeError(w, 404, "not_found")
		return
	}
	slices.SortStableFunc(mps, func(a, b FakeManufacturerPart) int {
		return strings.Compare(strings.ToLower(a.MPN), strings.ToLower(b.MPN))
	})
	items := []any{}
	for _, m := range mps {
		if s := cmp.Or(m.Status, "active"); want == "all" || s == want {
			items = append(items, map[string]any{
				"id": m.ID, "partId": id, "companyId": m.CompanyID, "mpn": m.MPN, "url": orNull(m.URL),
				"description": m.Description, "status": s,
			})
		}
	}
	fakeJSON(w, 200, map[string]any{"items": items})
}

func (p *Partbook) getSupplierParts(w http.ResponseWriter, r *http.Request) {
	want := cmp.Or(r.URL.Query().Get("status"), "active")
	p.mu.Lock()
	part, ok := p.parts[r.PathValue("id")]
	p.mu.Unlock()
	if !ok {
		fakeError(w, 404, "not_found")
		return
	}
	items := []any{}
	for _, s := range part.Suppliers {
		if st := cmp.Or(s.Status, "active"); want == "all" || st == want {
			items = append(items, map[string]any{
				"id": s.ID, "partId": part.ID, "companyId": s.CompanyID, "sku": orNull(s.SKU), "url": orNull(s.URL),
				"packQuantity": cmp.Or(s.PackQuantity, "1"), "packUnit": orNull(s.PackUnit),
				"manufacturerPartId": orNull(s.ManufacturerPartID), "description": s.Description, "status": st,
			})
		}
	}
	fakeJSON(w, 200, map[string]any{"items": items})
}

func (p *Partbook) listParameterTemplates(w http.ResponseWriter, _ *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	names := map[string]bool{}
	for _, part := range p.parts {
		for _, v := range part.Parameters {
			names[v.Name] = true
		}
	}
	items := []any{}
	for _, n := range slices.Sorted(maps.Keys(names)) {
		items = append(items, map[string]any{"id": "id of " + n, "name": n})
	}
	fakeJSON(w, 200, map[string]any{"items": items})
}

func (p *Partbook) getCategory(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.categories[id]; !ok {
		fakeError(w, 404, "not_found")
		return
	}
	fakeJSON(w, 200, p.categoryJSON(id))
}

func (p *Partbook) listCategories(w http.ResponseWriter, _ *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	ids := slices.SortedFunc(maps.Keys(p.categories), func(a, b string) int {
		return cmp.Or(strings.Compare(p.categoryName(a), p.categoryName(b)), strings.Compare(a, b))
	})
	items := []any{}
	for _, id := range ids {
		items = append(items, p.categoryJSON(id))
	}
	fakeJSON(w, 200, map[string]any{"items": items})
}

// categoryName and categoryJSON need p.mu held.
func (p *Partbook) categoryName(id string) string { return cmp.Or(p.catNames[id], id) }

func (p *Partbook) categoryJSON(id string) map[string]any {
	anc := p.categories[id]
	var parent any
	if len(anc) > 0 {
		parent = anc[len(anc)-1]
	}
	return map[string]any{
		"id": id, "name": p.categoryName(id), "parentId": parent,
		"ancestorIds": append([]string{}, anc...), "description": "",
	}
}

func (p *Partbook) getCompany(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	p.mu.Lock()
	name, ok := p.companies[id]
	p.mu.Unlock()
	if !ok {
		fakeError(w, 404, "not_found")
		return
	}
	fakeJSON(w, 200, map[string]any{"id": id, "name": name})
}
