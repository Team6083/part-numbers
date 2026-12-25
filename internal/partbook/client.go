// Package partbook reads purchased-part data from the partbook service with
// this service's own service account. It only ever reads.
//
// Every failure is one of four kinds, told apart with errors.Is: ErrNotFound
// (partbook says the object does not exist), ErrRejected (partbook says the
// request this service sent is wrong), ErrTimeout (partbook, or the identity
// provider asked for a token, did not answer in time) and ErrUnavailable
// (everything else, including a partbook that is not configured and a token
// that cannot be obtained). Nothing is retried.
//
// Calls carry the X-Request-ID of the incoming request found in their context.
package partbook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/team6083/part-numbers/internal/httpx"
	"github.com/team6083/part-numbers/internal/store"
)

var (
	// ErrUnavailable: partbook cannot be used.
	ErrUnavailable = errors.New("partbook unavailable")
	// ErrTimeout: a call to partbook or for a token took longer than the
	// configured limit.
	ErrTimeout = errors.New("partbook timeout")
	// ErrRejected: partbook answered 400, so this service sent a bad request.
	ErrRejected = errors.New("partbook rejected the request")
	// ErrNotFound: partbook answered 404 not_found.
	ErrNotFound = errors.New("partbook object not found")
	// ErrNotConfigured is the ErrUnavailable of a client without a base URL.
	ErrNotConfigured = fmt.Errorf("%w: not configured", ErrUnavailable)
)

const (
	// DefaultTimeout limits one call when Options.Timeout is zero.
	DefaultTimeout = 5 * time.Second
	// apiPath is where partbook's API is below its root.
	apiPath = "/api/v1"
	// maxBody bounds a partbook answer; the manufacturer and supplier parts
	// of a part are not paginated and part pages carry every parameter.
	maxBody = 8 << 20
)

// Options configure a Client.
type Options struct {
	// BaseURL is the root URL of the partbook service, without the API path;
	// the client adds that itself. Empty makes every call fail with
	// ErrNotConfigured.
	BaseURL string
	// Issuer is the OIDC issuer whose token endpoint issues the service
	// account's tokens.
	Issuer       string
	ClientID     string
	ClientSecret string
	// Timeout limits each HTTP call.
	Timeout time.Duration
	// HTTPClient overrides the transport (tests).
	HTTPClient *http.Client
	// Now overrides the clock (tests).
	Now func() time.Time
}

// Client talks to partbook. It performs no network I/O until first used.
type Client struct {
	base    string
	timeout time.Duration
	http    *http.Client
	tokens  *tokenSource
}

// New builds a client.
func New(o Options) *Client {
	if o.Timeout <= 0 {
		o.Timeout = DefaultTimeout
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	hc := &http.Client{}
	if o.HTTPClient != nil {
		*hc = *o.HTTPClient
	}
	// A redirect could resend the client secret or the token elsewhere.
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{
		base: strings.TrimRight(o.BaseURL, "/"), timeout: o.Timeout, http: hc,
		tokens: &tokenSource{
			issuer: o.Issuer, clientID: o.ClientID, secret: o.ClientSecret,
			timeout: o.Timeout, http: hc, now: o.Now,
		},
	}
}

// Configured reports whether a base URL is set.
func (c *Client) Configured() bool { return c.base != "" }

// get reads the API resource path (such as "/parts") into dst.
func (c *Client) get(ctx context.Context, path string, dst any) error {
	if !c.Configured() {
		return ErrNotConfigured
	}
	token, err := c.tokens.token(ctx)
	switch {
	case errors.Is(err, ErrTimeout):
		return err
	case err != nil:
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	cctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, c.base+apiPath+path, nil)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	setRequestID(req)
	// Errors name the path without the query, which holds what the user
	// typed, so that it does not reach the logs.
	logPath, _, _ := strings.Cut(apiPath+path, "?")
	// classify tells a call that ran out of time from any other failure.
	classify := func(err error) error {
		if ctx.Err() == nil && errors.Is(cctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("%w: GET %s: %w", ErrTimeout, logPath, err)
		}
		return fmt.Errorf("%w: GET %s: %w", ErrUnavailable, logPath, err)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		// A *url.Error repeats the full URL, query included.
		var uerr *url.Error
		if errors.As(err, &uerr) {
			err = uerr.Err
		}
		return classify(err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
		if err := json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(dst); err != nil {
			return classify(err)
		}
		return nil
	case http.StatusBadRequest:
		return fmt.Errorf("%w: GET %s: status %d", ErrRejected, logPath, resp.StatusCode)
	case http.StatusNotFound:
		// Only partbook's own error envelope means the object is gone; a bare
		// 404 from a proxy or a wrong base URL must not.
		var body struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(&body) == nil && body.Error.Code == "not_found" {
			return fmt.Errorf("%w: GET %s", ErrNotFound, logPath)
		}
	case http.StatusUnauthorized:
		c.tokens.forget(token)
	}
	return classify(fmt.Errorf("status %d", resp.StatusCode))
}

// setRequestID forwards the id of the request being served, if there is one.
func setRequestID(req *http.Request) {
	if id := httpx.RequestID(req.Context()); id != "" {
		req.Header.Set("X-Request-ID", id)
	}
}

// Part is what this service keeps about a partbook part.
type Part struct {
	ID         string
	CategoryID string
	// CategoryPath is the category ids from the top-level category down to
	// CategoryID.
	CategoryPath []string
	// Details has everything but FetchedAt.
	Details store.PartbookDetails
}

type category struct {
	name string
	path []string // ids from the top-level category down to this one
}

// Memo remembers the categories, companies and parameter names already read,
// so that one request asks for each of them only once. It is not safe for
// concurrent use and must not outlive the request.
type Memo struct {
	categories map[string]category
	companies  map[string]string
	parameters map[string]string // template id -> name; nil until read
}

// NewMemo returns an empty memo.
func NewMemo() *Memo {
	return &Memo{categories: map[string]category{}, companies: map[string]string{}}
}

type partDoc struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Description string  `json:"description"`
	CategoryID  string  `json:"categoryId"`
	Unit        *string `json:"unit"`
	Status      string  `json:"status"`
	Parameters  []struct {
		TemplateID string  `json:"templateId"`
		Value      string  `json:"value"`
		Unit       *string `json:"unit"`
	} `json:"effectiveParameters"`
}

// FetchPart reads a part with everything that is shown about it. ErrNotFound
// means the part does not exist.
func (c *Client) FetchPart(ctx context.Context, id string, memo *Memo) (*Part, error) {
	if memo == nil {
		memo = NewMemo()
	}
	var p partDoc
	if err := c.get(ctx, "/parts/"+url.PathEscape(id), &p); err != nil {
		return nil, err
	}
	out := &Part{ID: id, CategoryID: p.CategoryID, Details: store.PartbookDetails{
		Name: p.Name, Description: p.Description, Unit: p.Unit, Status: p.Status, Category: []string{},
	}}
	d := &out.Details

	path, err := c.CategoryPath(ctx, p.CategoryID, memo)
	switch {
	case errors.Is(err, ErrNotFound):
		// Deleted between the two calls; keep what is known.
		path = []string{p.CategoryID}
	case err != nil:
		return nil, err
	default:
		for _, cid := range path {
			cat, err := c.category(ctx, cid, memo)
			if errors.Is(err, ErrNotFound) {
				continue
			}
			if err != nil {
				return nil, err
			}
			d.Category = append(d.Category, cat.name)
		}
	}
	out.CategoryPath = path

	if d.Parameters, err = c.parameters(ctx, &p, memo); err != nil {
		return nil, err
	}
	if d.ManufacturerParts, err = c.manufacturerParts(ctx, id, memo); err != nil {
		return nil, err
	}
	if d.SupplierParts, err = c.supplierParts(ctx, id, memo); err != nil {
		return nil, err
	}
	return out, nil
}

// parameters names the effective parameter values of p. The names are read
// again for a template created since; a value whose template was deleted
// between the calls is left out.
func (c *Client) parameters(ctx context.Context, p *partDoc, memo *Memo) ([]store.PartbookParameter, error) {
	out := []store.PartbookParameter{}
	if len(p.Parameters) == 0 {
		return out, nil
	}
	known := func() bool {
		for _, v := range p.Parameters {
			if _, ok := memo.parameters[v.TemplateID]; !ok {
				return false
			}
		}
		return true
	}
	if !known() {
		var list struct {
			Items []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"items"`
		}
		if err := c.getList(ctx, "/parameter-templates", &list); err != nil {
			return nil, err
		}
		memo.parameters = make(map[string]string, len(list.Items))
		for _, t := range list.Items {
			memo.parameters[t.ID] = t.Name
		}
	}
	for _, v := range p.Parameters {
		if name, ok := memo.parameters[v.TemplateID]; ok {
			out = append(out, store.PartbookParameter{Name: name, Value: v.Value, Unit: v.Unit})
		}
	}
	return out, nil
}

// manufacturerParts reads the active manufacturer parts of part id.
func (c *Client) manufacturerParts(ctx context.Context, id string, memo *Memo) ([]store.PartbookManufacturerPart, error) {
	var list struct {
		Items []struct {
			ID          string  `json:"id"`
			CompanyID   string  `json:"companyId"`
			MPN         string  `json:"mpn"`
			URL         *string `json:"url"`
			Description string  `json:"description"`
		} `json:"items"`
	}
	if err := c.get(ctx, "/parts/"+url.PathEscape(id)+"/manufacturer-parts?status=active", &list); err != nil {
		return nil, err
	}
	out := make([]store.PartbookManufacturerPart, len(list.Items))
	for i, it := range list.Items {
		company, err := c.companyName(ctx, it.CompanyID, memo)
		if err != nil {
			return nil, err
		}
		out[i] = store.PartbookManufacturerPart{ID: it.ID, Company: company, MPN: it.MPN, URL: it.URL, Description: it.Description}
	}
	return out, nil
}

// supplierParts reads the active supplier parts of part id.
func (c *Client) supplierParts(ctx context.Context, id string, memo *Memo) ([]store.PartbookSupplierPart, error) {
	var list struct {
		Items []struct {
			ID                 string  `json:"id"`
			CompanyID          string  `json:"companyId"`
			SKU                *string `json:"sku"`
			URL                *string `json:"url"`
			PackQuantity       string  `json:"packQuantity"`
			PackUnit           *string `json:"packUnit"`
			ManufacturerPartID *string `json:"manufacturerPartId"`
			Description        string  `json:"description"`
		} `json:"items"`
	}
	if err := c.get(ctx, "/parts/"+url.PathEscape(id)+"/supplier-parts?status=active", &list); err != nil {
		return nil, err
	}
	out := make([]store.PartbookSupplierPart, len(list.Items))
	for i, it := range list.Items {
		company, err := c.companyName(ctx, it.CompanyID, memo)
		if err != nil {
			return nil, err
		}
		out[i] = store.PartbookSupplierPart{
			ID: it.ID, Company: company, SKU: it.SKU, URL: it.URL, PackQuantity: it.PackQuantity, PackUnit: it.PackUnit,
			ManufacturerPartID: it.ManufacturerPartID, Description: it.Description,
		}
	}
	return out, nil
}

// CategoryPath is the ids from the top-level category down to category id.
// ErrNotFound means the category does not exist. memo may be nil.
func (c *Client) CategoryPath(ctx context.Context, id string, memo *Memo) ([]string, error) {
	cat, err := c.category(ctx, id, memo)
	return cat.path, err
}

func (c *Client) category(ctx context.Context, id string, memo *Memo) (category, error) {
	if memo != nil {
		if cat, ok := memo.categories[id]; ok {
			return cat, nil
		}
	}
	var doc struct {
		Name        string   `json:"name"`
		AncestorIDs []string `json:"ancestorIds"`
	}
	if err := c.get(ctx, "/categories/"+url.PathEscape(id), &doc); err != nil {
		return category{}, err
	}
	cat := category{name: doc.Name, path: append(append([]string{}, doc.AncestorIDs...), id)}
	if memo != nil {
		memo.categories[id] = cat
	}
	return cat, nil
}

// getList is get for a list endpoint that never answers not_found when the
// base URL is right, so that ErrNotFound cannot be taken for a missing part.
func (c *Client) getList(ctx context.Context, path string, dst any) error {
	err := c.get(ctx, path, dst)
	if errors.Is(err, ErrNotFound) {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	return err
}

// companyName is "" for a company that no longer exists.
func (c *Client) companyName(ctx context.Context, id string, memo *Memo) (string, error) {
	if n, ok := memo.companies[id]; ok {
		return n, nil
	}
	var co struct {
		Name string `json:"name"`
	}
	if err := c.get(ctx, "/companies/"+url.PathEscape(id), &co); err != nil && !errors.Is(err, ErrNotFound) {
		return "", err
	}
	memo.companies[id] = co.Name
	return co.Name, nil
}

// Category is one partbook category.
type Category struct {
	ID       string
	Name     string
	ParentID *string // nil for a top-level category
}

// ListCategories returns every category, in partbook's order.
func (c *Client) ListCategories(ctx context.Context) ([]Category, error) {
	var list struct {
		Items []struct {
			ID       string  `json:"id"`
			Name     string  `json:"name"`
			ParentID *string `json:"parentId"`
		} `json:"items"`
	}
	if err := c.getList(ctx, "/categories", &list); err != nil {
		return nil, err
	}
	out := make([]Category, len(list.Items))
	for i, it := range list.Items {
		out[i] = Category(it)
	}
	return out, nil
}

// Hit is one search result.
type Hit struct {
	ID         string
	Name       string
	CategoryID string
	Status     string
}

// Search returns at most limit active parts whose name contains q, in
// partbook's order.
func (c *Client) Search(ctx context.Context, q string, limit int) ([]Hit, error) {
	var page struct {
		Items []partDoc `json:"items"`
	}
	query := url.Values{"q": {q}, "limit": {strconv.Itoa(limit)}}
	if err := c.getList(ctx, "/parts?"+query.Encode(), &page); err != nil {
		return nil, err
	}
	if len(page.Items) > limit {
		page.Items = page.Items[:limit]
	}
	out := make([]Hit, len(page.Items))
	for i, p := range page.Items {
		out[i] = Hit{ID: p.ID, Name: p.Name, CategoryID: p.CategoryID, Status: p.Status}
	}
	return out, nil
}
