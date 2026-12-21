package auth_test

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/part-numbers/internal/auth"
	"github.com/team6083/part-numbers/internal/store"
	"github.com/team6083/part-numbers/internal/testutil"
)

func principal(sub, name, email string) *auth.Principal {
	return &auth.Principal{Sub: sub, Name: name, Email: email, Allowed: true}
}

func TestUsersTouch(t *testing.T) {
	s := testutil.NewStore(t)
	u := auth.NewUsers(s)
	ctx := context.Background()

	if err := u.Touch(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if err := u.Touch(ctx, principal("s1", "Alice", "alice@example.com")); err != nil {
		t.Fatal(err)
	}
	got, err := u.Get(ctx, "s1")
	if err != nil || got.Name != "Alice" || got.Email != "alice@example.com" || got.FirstSeenAt.IsZero() {
		t.Fatalf("%v %+v", err, got)
	}
	first := got.FirstSeenAt

	// Unchanged profile: served from the cache, no write (the document is left
	// alone even though we tamper with it).
	if _, err := s.Users().UpdateOne(ctx, bson.M{"_id": "s1"}, bson.M{"$set": bson.M{"name": "tampered"}}); err != nil {
		t.Fatal(err)
	}
	if err := u.Touch(ctx, principal("s1", "Alice", "alice@example.com")); err != nil {
		t.Fatal(err)
	}
	if got, _ := u.Get(ctx, "s1"); got.Name != "tampered" {
		t.Fatal("unchanged profile caused a write")
	}

	// A fresh process (no cache) sees the difference and repairs it; changed
	// email/name update the document and keep firstSeenAt.
	u2 := auth.NewUsers(s)
	if err := u2.Touch(ctx, principal("s1", "Alice B", "alice.b@example.com")); err != nil {
		t.Fatal(err)
	}
	got, _ = u2.Get(ctx, "s1")
	if got.Name != "Alice B" || got.Email != "alice.b@example.com" || !got.FirstSeenAt.Equal(first) {
		t.Fatalf("%+v", got)
	}
	// Same Users, changed name: the cache must not hide the change.
	if err := u2.Touch(ctx, principal("s1", "Alice C", "alice.b@example.com")); err != nil {
		t.Fatal(err)
	}
	if got, _ := u2.Get(ctx, "s1"); got.Name != "Alice C" {
		t.Fatalf("%+v", got)
	}

	if _, err := u.Get(ctx, "nobody"); !errors.Is(err, auth.ErrUserNotFound) {
		t.Fatalf("err = %v", err)
	}
	n, _ := s.Users().CountDocuments(ctx, bson.M{})
	if n != 1 {
		t.Fatalf("users = %d", n)
	}
}

func TestUsersConcurrentFirstTouch(t *testing.T) {
	s := testutil.NewStore(t)
	ctx := context.Background()
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		go func() { errs <- auth.NewUsers(s).Touch(ctx, principal("s1", "A", "a@x.io")) }()
	}
	for i := 0; i < 8; i++ {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
}

func TestUsersSearch(t *testing.T) {
	s := testutil.NewStore(t)
	u := auth.NewUsers(s)
	ctx := context.Background()
	for i := 0; i < 25; i++ {
		_ = u.Touch(ctx, principal(fmt.Sprintf("bulk%02d", i), fmt.Sprintf("Bulk %02d", i), fmt.Sprintf("bulk%02d@example.com", i)))
	}
	_ = u.Touch(ctx, principal("a", "Alice Smith", "asmith@example.com"))
	_ = u.Touch(ctx, principal("b", "bob.o'neil", "BOB@Example.com"))
	_ = u.Touch(ctx, principal("c", "x", "a.b@example.com"))
	names := func(q string, limit int) []string {
		us, err := u.Search(ctx, q, limit)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, x := range us {
			out = append(out, x.ID)
		}
		return out
	}
	if got := names("ali", 0); len(got) != 1 || got[0] != "a" {
		t.Fatalf("name prefix, case-insensitive: %v", got)
	}
	if got := names("BOB@", 0); len(got) != 1 || got[0] != "b" {
		t.Fatalf("email prefix, case-insensitive: %v", got)
	}
	if got := names("smith", 0); len(got) != 0 {
		t.Fatalf("infix matched: %v", got)
	}
	if got := names("a.b", 0); len(got) != 1 || got[0] != "c" {
		t.Fatalf("regex metacharacters must be literal: %v", got)
	}
	if got := names("bulk", 0); len(got) != auth.MaxSearchResults {
		t.Fatalf("limit: %d", len(got))
	}
	if got := names("bulk", 3); len(got) != 3 {
		t.Fatalf("limit 3: %d", len(got))
	}
	if got := names("bulk", 500); len(got) != auth.MaxSearchResults {
		t.Fatalf("limit clamp: %d", len(got))
	}
}

func TestAuthenticatorUpsertsUser(t *testing.T) {
	s := testutil.NewStore(t)
	iss := testutil.NewIssuer(t)
	cfg := testutil.Config(t, iss.URL, map[string]string{"ALLOWED_ROLES": "staff"})
	a := &auth.Authenticator{Verifier: auth.NewVerifier(cfg, auth.VerifierOptions{}), Users: auth.NewUsers(s)}
	call := func(tk testutil.Token) error {
		r := httptest.NewRequest("GET", "/x", nil)
		r.Header.Set("Authorization", "Bearer "+iss.Sign(t, tk))
		_, err := a.Authenticate(r)
		return err
	}
	tk := iss.Token("s1")
	tk.RealmRoles = []string{"staff"}
	if err := call(tk); err != nil {
		t.Fatal(err)
	}
	tk.Email = "new@example.com"
	if err := call(tk); err != nil {
		t.Fatal(err)
	}
	got, err := a.Users.Get(context.Background(), "s1")
	if err != nil || got.Email != "new@example.com" {
		t.Fatalf("%v %+v", err, got)
	}
	// A caller without an allowed role is not recorded.
	bad := iss.Token("s2")
	if err := call(bad); !errors.Is(err, auth.ErrMissingRole) {
		t.Fatalf("%v", err)
	}
	if _, err := a.Users.Get(context.Background(), "s2"); !errors.Is(err, auth.ErrUserNotFound) {
		t.Fatal("disallowed caller was stored")
	}
	var _ store.User
}
