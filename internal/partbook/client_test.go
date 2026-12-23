package partbook_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/team6083/part-numbers/internal/partbook"
	"github.com/team6083/part-numbers/internal/testutil"
)

const (
	partA   = "0123456789abcdef01234567"
	partB   = "89abcdef0123456789abcdef"
	catTop  = "aaaaaaaaaaaaaaaaaaaaaaaa"
	catSub  = "bbbbbbbbbbbbbbbbbbbbbbbb"
	company = "cccccccccccccccccccccccc"
)

type env struct {
	iss *testutil.Issuer
	pb  *testutil.Partbook
	now time.Time
}

func newEnv(t *testing.T) *env {
	iss := testutil.NewIssuer(t)
	pb := testutil.NewPartbook(t, iss)
	pb.AddCategory(catTop)
	pb.AddCategory(catSub, catTop)
	pb.AddCompany(company, "NSK")
	pb.PutPart(testutil.FakePart{ID: partA, Name: "Flange bearing", CategoryID: catSub},
		testutil.FakeManufacturerPart{CompanyID: company, MPN: "Z-9"},
		testutil.FakeManufacturerPart{CompanyID: company, MPN: "F-608"},
		testutil.FakeManufacturerPart{CompanyID: company, MPN: "A-1", Status: "inactive"})
	pb.PutPart(testutil.FakePart{ID: partB, Name: "Plain bearing", CategoryID: catSub, Status: "inactive"},
		testutil.FakeManufacturerPart{CompanyID: company, MPN: "P-1"})
	return &env{iss: iss, pb: pb, now: time.Now()}
}

func (e *env) client(mods ...func(*partbook.Options)) *partbook.Client {
	o := partbook.Options{
		BaseURL: e.pb.URL, Issuer: e.iss.URL, ClientID: testutil.PartbookClientID,
		ClientSecret: testutil.PartbookClientSecret, Now: func() time.Time { return e.now },
	}
	for _, m := range mods {
		m(&o)
	}
	return partbook.New(o)
}

func TestFetchPart(t *testing.T) {
	e := newEnv(t)
	c := e.client()
	memo := partbook.NewMemo()
	p, err := c.FetchPart(t.Context(), partA, memo)
	if err != nil {
		t.Fatal(err)
	}
	// The first active manufacturer part by mpn.
	if p.Name != "Flange bearing" || p.Brand != "NSK" || p.Model != "F-608" || p.Status != "active" ||
		p.CategoryID != catSub || !slices.Equal(p.CategoryPath, []string{catTop, catSub}) {
		t.Fatalf("%+v", p)
	}
	if p, err = c.FetchPart(t.Context(), partB, memo); err != nil || p.Status != "inactive" {
		t.Fatalf("%v %+v", err, p)
	}
	if n, m := e.pb.Calls("/categories/"+catSub), e.pb.Calls("/companies/"+company); n != 1 || m != 1 {
		t.Fatalf("category read %d times, company %d times", n, m)
	}
	e.pb.PutPart(testutil.FakePart{ID: partA, Name: "Bare", CategoryID: catTop})
	p, err = c.FetchPart(t.Context(), partA, nil)
	if err != nil || p.Brand != "" || p.Model != "" || !slices.Equal(p.CategoryPath, []string{catTop}) {
		t.Fatalf("%v %+v", err, p)
	}
}

func TestSearch(t *testing.T) {
	e := newEnv(t)
	hits, err := e.client().Search(t.Context(), "BEAR", 5)
	if err != nil || len(hits) != 1 || hits[0].ID != partA || hits[0].CategoryID != catSub {
		t.Fatalf("%v %+v", err, hits)
	}
}

func TestErrors(t *testing.T) {
	e := newEnv(t)
	c := e.client(func(o *partbook.Options) { o.Timeout = 500 * time.Millisecond })
	want := func(c *partbook.Client, kind error) {
		t.Helper()
		_, err := c.FetchPart(t.Context(), partA, nil)
		if !errors.Is(err, kind) {
			t.Fatalf("err = %v, want %v", err, kind)
		}
		if strings.Contains(err.Error(), testutil.PartbookClientSecret) || strings.Contains(err.Error(), "eyJ") {
			t.Fatalf("error leaks a credential: %v", err)
		}
	}
	for _, status := range []int{500, 502, 503, 504, 400, 403} {
		e.pb.Fail(status)
		want(c, partbook.ErrUnavailable)
	}
	e.pb.Fail(404)
	want(c, partbook.ErrNotFound)
	e.pb.Fail(0)
	e.pb.Slow(2 * time.Second)
	want(c, partbook.ErrTimeout)
	e.pb.Slow(0)
	want(e.client(func(o *partbook.Options) { o.BaseURL = "" }), partbook.ErrNotConfigured)
	want(e.client(func(o *partbook.Options) { o.BaseURL = "http://127.0.0.1:1/api/v1" }), partbook.ErrUnavailable)
	want(e.client(func(o *partbook.Options) { o.ClientSecret = "wrong" }), partbook.ErrUnavailable)
	// A 404 that is not partbook's own answer does not mean "gone".
	want(e.client(func(o *partbook.Options) { o.BaseURL = e.iss.URL }), partbook.ErrUnavailable)
}

func TestTokenIsCachedAndRefetched(t *testing.T) {
	e := newEnv(t)
	e.iss.SetTokenTTL(5 * time.Minute)
	c := e.client()
	call := func(tokens int64) {
		t.Helper()
		if _, err := c.Search(t.Context(), "bearing", 1); err != nil {
			t.Fatal(err)
		}
		if got := e.iss.TokenRequests(); got != tokens {
			t.Fatalf("%d token requests, want %d", got, tokens)
		}
	}
	call(1)
	call(1)
	start := e.now
	e.now = start.Add(4*time.Minute + 29*time.Second)
	call(1)
	e.now = start.Add(4*time.Minute + 30*time.Second)
	call(2)
	if got := e.iss.DiscoveryFetches(); got != 1 {
		t.Fatalf("%d discovery fetches", got)
	}
}

func TestTokenFailureIsNotCached(t *testing.T) {
	e := newEnv(t)
	c := e.client()
	e.iss.SetDown(true)
	if _, err := c.Search(t.Context(), "x", 1); !errors.Is(err, partbook.ErrUnavailable) {
		t.Fatalf("discovery down: %v", err)
	}
	e.iss.SetDown(false)
	e.iss.SetTokenFail(true)
	if _, err := c.Search(t.Context(), "x", 1); !errors.Is(err, partbook.ErrUnavailable) {
		t.Fatalf("token endpoint down: %v", err)
	}
	e.iss.SetTokenFail(false)
	if _, err := c.Search(t.Context(), "x", 1); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentCallersShareOneTokenFetch(t *testing.T) {
	e := newEnv(t)
	c := e.client()
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if _, err := c.Search(context.Background(), "bearing", 1); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if got := e.iss.TokenRequests(); got != 1 {
		t.Fatalf("%d token requests", got)
	}
}
