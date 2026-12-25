package auth_test

import (
	"context"
	"maps"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/part-numbers/internal/auth"
	"github.com/team6083/part-numbers/internal/store"
	"github.com/team6083/part-numbers/internal/testutil"
)

func TestNameProfileFromToken(t *testing.T) {
	s := testutil.NewStore(t)
	iss := testutil.NewIssuer(t)
	a := &auth.Authenticator{
		Verifier: auth.NewVerifier(testutil.Config(t, iss.URL, nil), auth.VerifierOptions{}), Users: auth.NewUsers(s),
	}
	long := strings.Repeat("林", 200)
	// The steps share one Users, so its cache must not hide any change.
	for _, tc := range []struct {
		step     string
		extra    map[string]any
		wantName string
		want     store.NameProfile
	}{
		{"all claims, nothing else", map[string]any{
			"given_name": "怡君", "family_name": "林", "middle_name": "M", "nickname": "Jun",
			"name_preference": "nickname", "name_order_preference": "family_given", "groups": []string{"/6083"}, "locale": "zh",
		}, "Test s1", store.NameProfile{
			"name": "Test s1", "given_name": "怡君", "family_name": "林", "middle_name": "M", "nickname": "Jun",
			"name_preference": "nickname", "name_order_preference": "family_given",
		}},
		{"claims that are gone", map[string]any{"given_name": "怡君", "nickname": "Jun"}, "Test s1",
			store.NameProfile{"name": "Test s1", "given_name": "怡君", "nickname": "Jun"}},
		{"only the nickname changed", map[string]any{"given_name": "怡君", "nickname": "J"}, "Test s1",
			store.NameProfile{"name": "Test s1", "given_name": "怡君", "nickname": "J"}},
		{"bad claims", map[string]any{"given_name": 5, "family_name": []string{"x"}, "nickname": long + "林", "middle_name": long}, "Test s1",
			store.NameProfile{"name": "Test s1", "middle_name": long}},
		{"name is not a string", map[string]any{"name": 5}, "s1", nil},
	} {
		tk := iss.Token("s1")
		tk.Extra = tc.extra
		r := httptest.NewRequest("GET", "/x", nil)
		r.Header.Set("Authorization", "Bearer "+iss.Sign(t, tk))
		if _, err := a.Authenticate(r); err != nil {
			t.Fatalf("%s: %v", tc.step, err)
		}
		got, err := a.Users.Get(context.Background(), "s1")
		if err != nil || got.Name != tc.wantName || !maps.Equal(got.Profile, tc.want) {
			t.Fatalf("%s: %v %+v", tc.step, err, got)
		}
	}
}

func TestBackfillSearchNames(t *testing.T) {
	s := testutil.NewStore(t)
	ctx := context.Background()
	u := auth.NewUsers(s)
	if err := u.Touch(ctx, principal("new", "New User", "new@example.com")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Users().InsertOne(ctx, bson.M{"_id": "old", "email": "Old@example.com", "name": "Alice"}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := u.BackfillSearchNames(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{"ali", "old@"} {
		if us, err := u.Search(ctx, q, 0); err != nil || len(us) != 1 || us[0].ID != "old" {
			t.Fatalf("%q: %v %+v", q, err, us)
		}
	}
	if got, _ := u.Get(ctx, "new"); !slices.Equal(got.SearchNames, []string{"new@example.com", "new user"}) {
		t.Fatalf("%+v", got)
	}
}
