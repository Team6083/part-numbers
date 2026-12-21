package auth

import (
	"context"
	"errors"
	"regexp"
	"sync"
	"time"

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
)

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
	at          time.Time
}

// NewUsers returns the profile store backed by s.
func NewUsers(s *store.Store) *Users {
	return &Users{coll: s.Users(), now: time.Now, cache: map[string]touched{}}
}

// Touch records p's profile: it creates the user on first sight and updates
// email/name when they differ. Anonymous callers are ignored. Nothing is
// written when the profile is unchanged.
func (u *Users) Touch(ctx context.Context, p *Principal) error {
	if p == nil {
		return nil
	}
	now := u.now()
	u.mu.Lock()
	c, ok := u.cache[p.Sub]
	u.mu.Unlock()
	if ok && c.email == p.Email && c.name == p.Name && now.Sub(c.at) < touchCacheTTL {
		return nil
	}

	var cur store.User
	err := u.coll.FindOne(ctx, bson.M{"_id": p.Sub}).Decode(&cur)
	switch {
	case errors.Is(err, mongo.ErrNoDocuments):
		_, err = u.coll.InsertOne(ctx, store.User{ID: p.Sub, Email: p.Email, Name: p.Name, FirstSeenAt: now.UTC()})
		if store.IsDuplicateKey(err) { // concurrent first request
			_, err = u.coll.UpdateOne(ctx, bson.M{"_id": p.Sub}, bson.M{"$set": bson.M{"email": p.Email, "name": p.Name}})
		}
	case err != nil:
		return err
	case cur.Email != p.Email || cur.Name != p.Name:
		_, err = u.coll.UpdateOne(ctx, bson.M{"_id": p.Sub}, bson.M{"$set": bson.M{"email": p.Email, "name": p.Name}})
	}
	if err != nil {
		return err
	}
	u.mu.Lock()
	if len(u.cache) >= touchCacheSize {
		u.cache = map[string]touched{}
	}
	u.cache[p.Sub] = touched{email: p.Email, name: p.Name, at: now}
	u.mu.Unlock()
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

// Search returns users whose email or name starts with query, ignoring case,
// ordered by name then email. limit is clamped to 1..MaxSearchResults (0 means
// the maximum). An empty query matches everyone.
func (u *Users) Search(ctx context.Context, query string, limit int) ([]store.User, error) {
	if limit <= 0 || limit > MaxSearchResults {
		limit = MaxSearchResults
	}
	filter := bson.M{}
	if query != "" {
		re := bson.Regex{Pattern: "^" + regexp.QuoteMeta(query), Options: "i"}
		filter = bson.M{"$or": bson.A{bson.M{"email": re}, bson.M{"name": re}}}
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
