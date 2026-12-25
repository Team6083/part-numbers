package auth

import (
	"context"
	"errors"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/part-numbers/internal/store"
)

// ErrUserNotFound is returned by Users.Get for an unknown sub.
var ErrUserNotFound = errors.New("auth: user not found")

// MaxSearchResults is the cap of Users.Search.
const MaxSearchResults = 20

const (
	touchCacheTTL  = 5 * time.Minute
	touchCacheSize = 10000

	maxNameClaim = 200 // characters
)

// nameClaims are the claims kept as the name profile of a user.
var nameClaims = []string{
	"name", "given_name", "family_name", "middle_name", "nickname", "name_preference", "name_order_preference",
}

// nameProfile picks the name claims out of a token. A claim that is not a
// string or is too long is left out. The result is nil if none remains.
func nameProfile(claims map[string]any) store.NameProfile {
	var out store.NameProfile
	for _, c := range nameClaims {
		s, ok := claims[c].(string)
		if !ok || utf8.RuneCountInString(s) > maxNameClaim {
			continue
		}
		if out == nil {
			out = store.NameProfile{}
		}
		out[c] = s
	}
	return out
}

// searchNames returns what a search for the user matches the start of.
func searchNames(email, name string, profile store.NameProfile) []string {
	given, family := profile["given_name"], profile["family_name"]
	out := []string{}
	for _, s := range []string{email, name, profile["nickname"], given, family, family + given} {
		if s = strings.ToLower(s); s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// Users maintains the users collection (profiles seen in tokens). The
// in-memory cache only avoids redundant reads and writes; the collection is
// the source of truth.
type Users struct {
	coll *mongo.Collection
	now  func() time.Time

	mu    sync.Mutex
	cache map[string]touched
}

type touched struct {
	email, name string
	profile     store.NameProfile
	at          time.Time
}

// NewUsers returns the profile store backed by s.
func NewUsers(s *store.Store) *Users {
	return &Users{coll: s.Users(), now: time.Now, cache: map[string]touched{}}
}

// Touch records p's profile: it creates the user on first sight and updates
// it when the email, the name or the name profile differs. Anonymous callers are ignored. Nothing is
// written when the profile is unchanged.
func (u *Users) Touch(ctx context.Context, p *Principal) error {
	if p == nil {
		return nil
	}
	now := u.now()
	u.mu.Lock()
	c, ok := u.cache[p.Sub]
	u.mu.Unlock()
	if ok && c.email == p.Email && c.name == p.Name && maps.Equal(c.profile, p.Profile) && now.Sub(c.at) < touchCacheTTL {
		return nil
	}

	search := searchNames(p.Email, p.Name, p.Profile)
	// The profile is replaced as a whole, so claims that are gone disappear.
	update := bson.M{"$set": bson.M{"email": p.Email, "name": p.Name, "profile": p.Profile, "searchNames": search}}
	var cur store.User
	err := u.coll.FindOne(ctx, bson.M{"_id": p.Sub}).Decode(&cur)
	switch {
	case errors.Is(err, mongo.ErrNoDocuments):
		_, err = u.coll.InsertOne(ctx, store.User{
			ID: p.Sub, Email: p.Email, Name: p.Name, Profile: p.Profile, SearchNames: search, FirstSeenAt: now.UTC(),
		})
		if store.IsDuplicateKey(err) { // concurrent first request
			_, err = u.coll.UpdateOne(ctx, bson.M{"_id": p.Sub}, update)
		}
	case err != nil:
		return err
	case cur.Email != p.Email || cur.Name != p.Name || !maps.Equal(cur.Profile, p.Profile) ||
		!slices.Equal(cur.SearchNames, search):
		_, err = u.coll.UpdateOne(ctx, bson.M{"_id": p.Sub}, update)
	}
	if err != nil {
		return err
	}
	u.mu.Lock()
	if len(u.cache) >= touchCacheSize {
		u.cache = map[string]touched{}
	}
	u.cache[p.Sub] = touched{email: p.Email, name: p.Name, profile: p.Profile, at: now}
	u.mu.Unlock()
	return nil
}

// RepairSearchNames recomputes the search names that do not match the rest of
// the user: those stored before searchNames existed, and those of users an
// older version of the service has updated since. It is safe to call on every
// start.
func (u *Users) RepairSearchNames(ctx context.Context) error {
	cur, err := u.coll.Find(ctx, bson.M{})
	if err != nil {
		return err
	}
	var users []store.User
	if err := cur.All(ctx, &users); err != nil {
		return err
	}
	for _, x := range users {
		// Only what was read is replaced: the user may have signed in since.
		filter := bson.M{"_id": x.ID, "email": x.Email, "name": x.Name, "searchNames": x.SearchNames}
		set := bson.M{}
		// An older version changes the name but not the profile. The new claims
		// are unknown until the user's next request, so drop the old ones.
		if n := x.Profile["name"]; n != "" && n != x.Name {
			filter["profile.name"] = n
			x.Profile = nil
			set["profile"] = nil
		}
		if want := searchNames(x.Email, x.Name, x.Profile); !slices.Equal(want, x.SearchNames) {
			set["searchNames"] = want
		}
		if len(set) == 0 {
			continue
		}
		if _, err := u.coll.UpdateOne(ctx, filter, bson.M{"$set": set}); err != nil {
			return err
		}
	}
	return nil
}

// Get returns the user with the given sub, or ErrUserNotFound.
func (u *Users) Get(ctx context.Context, sub string) (*store.User, error) {
	var out store.User
	err := u.coll.FindOne(ctx, bson.M{"_id": sub}).Decode(&out)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, ErrUserNotFound
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// Search returns users with a search name (see searchNames) that starts with query, ignoring case,
// ordered by name then email. limit is clamped to 1..MaxSearchResults (0 means
// the maximum). An empty query matches everyone.
func (u *Users) Search(ctx context.Context, query string, limit int) ([]store.User, error) {
	if limit <= 0 || limit > MaxSearchResults {
		limit = MaxSearchResults
	}
	filter := bson.M{}
	if query != "" {
		// Both sides are lowercase: only a case-sensitive prefix can use the index.
		filter["searchNames"] = bson.Regex{Pattern: "^" + regexp.QuoteMeta(strings.ToLower(query))}
	}
	cur, err := u.coll.Find(ctx, filter, options.Find().
		SetSort(bson.D{{Key: "name", Value: 1}, {Key: "email", Value: 1}, {Key: "_id", Value: 1}}).
		SetLimit(int64(limit)))
	if err != nil {
		return nil, err
	}
	var out []store.User
	if err := cur.All(ctx, &out); err != nil {
		return nil, err
	}
	return out, nil
}
