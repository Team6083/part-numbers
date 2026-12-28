package store_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"

	"github.com/team6083/part-numbers/internal/store"
	"github.com/team6083/part-numbers/internal/testutil"
)

func TestMain(m *testing.M) { testutil.TestMain(m) }

func TestReplicaSetSupportsTransactions(t *testing.T) {
	s := testutil.NewStore(t)
	ctx := context.Background()

	var hello struct {
		SetName string `bson:"setName"`
		Primary bool   `bson:"isWritablePrimary"`
	}
	if err := s.DB().RunCommand(ctx, bson.D{{Key: "hello", Value: 1}}).Decode(&hello); err != nil {
		t.Fatal(err)
	}
	if hello.SetName == "" || !hello.Primary {
		t.Fatalf("not a replica set primary: %+v", hello)
	}

	err := s.RunTx(ctx, func(ctx context.Context) error {
		_, err := s.Orgs().InsertOne(ctx, store.Org{ID: store.NewID(), Key: "6083", Name: "Team", Version: 1})
		return err
	})
	if err != nil {
		t.Fatalf("transaction failed: %v", err)
	}
	if n, _ := s.Orgs().CountDocuments(ctx, bson.D{}); n != 1 {
		t.Fatalf("committed org count = %d", n)
	}

	// An error from the callback rolls everything back and is returned as is.
	boom := errors.New("boom")
	err = s.RunTx(ctx, func(ctx context.Context) error {
		if _, err := s.Orgs().InsertOne(ctx, store.Org{ID: store.NewID(), Key: "9999", Name: "X", Version: 1}); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if n, _ := s.Orgs().CountDocuments(ctx, bson.D{}); n != 1 {
		t.Fatalf("rolled-back insert is visible: %d orgs", n)
	}
}

func TestEnsureIndexes(t *testing.T) {
	s := testutil.NewStore(t) // NewStore already called EnsureIndexes
	ctx := context.Background()
	if err := s.EnsureIndexes(ctx); err != nil {
		t.Fatalf("second call must be idempotent: %v", err)
	}

	// Unique indexes really reject duplicates.
	a := store.Org{ID: store.NewID(), Key: "k", Name: "n", Version: 1}
	if _, err := s.Orgs().InsertOne(ctx, a); err != nil {
		t.Fatal(err)
	}
	a.ID = store.NewID()
	if _, err := s.Orgs().InsertOne(ctx, a); !store.IsDuplicateKey(err) {
		t.Fatalf("duplicate org key: %v", err)
	}

	p := store.Project{ID: store.NewID(), OrgID: "o", Key: "p", PrefixLower: "o-p", Version: 1}
	if _, err := s.Projects().InsertOne(ctx, p); err != nil {
		t.Fatal(err)
	}
	p2 := p
	p2.ID, p2.Key = store.NewID(), "q" // same prefixLower
	if _, err := s.Projects().InsertOne(ctx, p2); !store.IsDuplicateKey(err) {
		t.Fatalf("duplicate prefixLower: %v", err)
	}
	p3 := p
	p3.ID, p3.PrefixLower = store.NewID(), "other" // same (orgId, key)
	if _, err := s.Projects().InsertOne(ctx, p3); !store.IsDuplicateKey(err) {
		t.Fatalf("duplicate (orgId,key): %v", err)
	}

	it := store.Item{ID: store.NewID(), ProjectID: "p", Code: "P-0401", Version: 1}
	if _, err := s.Items().InsertOne(ctx, it); err != nil {
		t.Fatal(err)
	}
	it.ID = store.NewID()
	if _, err := s.Items().InsertOne(ctx, it); !store.IsDuplicateKey(err) {
		t.Fatalf("duplicate item code: %v", err)
	}

	al := store.PrefixAlias{Prefix: "Old", PrefixLower: "old", ProjectID: "p"}
	if _, err := s.PrefixAliases().InsertOne(ctx, al); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PrefixAliases().InsertOne(ctx, al); !store.IsDuplicateKey(err) {
		t.Fatalf("duplicate alias: %v", err)
	}

	b := store.Binding{ID: store.NewID(), ScopeType: "org", ScopeID: "o", SubjectType: "group", Subject: "/6083", Roles: []string{"viewer"}, Version: 1}
	if _, err := s.Bindings().InsertOne(ctx, b); err != nil {
		t.Fatal(err)
	}
	b.ID = store.NewID()
	if _, err := s.Bindings().InsertOne(ctx, b); !store.IsDuplicateKey(err) {
		t.Fatalf("duplicate binding: %v", err)
	}

	// Every required index exists.
	want := map[string][]string{
		store.CollOrgs:          {"key_unique"},
		store.CollProjects:      {"orgId_key_unique", "prefixLower_unique"},
		store.CollPrefixAliases: {"prefixLower_unique"},
		store.CollItems:         {"projectId_code_unique", "projectId_parentId"},
		store.CollBindings:      {"scope_subject_unique", "subject"},
		store.CollUsers:         {"searchNames"},
	}
	for coll, names := range want {
		cur, err := s.DB().Collection(coll).Indexes().List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var specs []bson.M
		if err := cur.All(ctx, &specs); err != nil {
			t.Fatal(err)
		}
		have := map[string]bool{}
		for _, sp := range specs {
			have[sp["name"].(string)] = true
		}
		for _, n := range names {
			if !have[n] {
				t.Errorf("%s: missing index %s", coll, n)
			}
		}
	}
}

func TestNewIDIsUniqueHex(t *testing.T) {
	a, b := store.NewID(), store.NewID()
	if a == b || len(a) != 24 {
		t.Fatalf("%q %q", a, b)
	}
}

// forceConflict makes fn's transaction hit a write conflict: after the
// transaction has taken its snapshot, a write outside the transaction changes
// the document the transaction then tries to update.
func forceConflict(t *testing.T, s *store.Store, txCtx context.Context, id string) error {
	t.Helper()
	coll := s.Orgs()
	// Pin the snapshot with a read inside the transaction.
	if err := coll.FindOne(txCtx, bson.D{{Key: "_id", Value: id}}).Err(); err != nil {
		return err
	}
	// Concurrent committed write outside the transaction.
	if _, err := coll.UpdateOne(context.Background(), bson.D{{Key: "_id", Value: id}}, bson.D{{Key: "$inc", Value: bson.D{{Key: "version", Value: 1}}}}); err != nil {
		t.Fatalf("outside write: %v", err)
	}
	_, err := coll.UpdateOne(txCtx, bson.D{{Key: "_id", Value: id}}, bson.D{{Key: "$set", Value: bson.D{{Key: "name", Value: "tx"}}}})
	return err
}

func TestRunTxRetriesWriteConflict(t *testing.T) {
	s := testutil.NewStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	id := store.NewID()
	if _, err := s.Orgs().InsertOne(ctx, store.Org{ID: id, Key: "a", Name: "orig", Version: 1}); err != nil {
		t.Fatal(err)
	}

	t.Run("recovers on second attempt", func(t *testing.T) {
		var attempts atomic.Int32
		err := s.RunTx(ctx, func(txCtx context.Context) error {
			if attempts.Add(1) == 1 {
				return forceConflict(t, s, txCtx, id)
			}
			_, err := s.Orgs().UpdateOne(txCtx, bson.D{{Key: "_id", Value: id}}, bson.D{{Key: "$set", Value: bson.D{{Key: "name", Value: "second"}}}})
			return err
		})
		if err != nil || attempts.Load() != 2 {
			t.Fatalf("err=%v attempts=%d", err, attempts.Load())
		}
		var o store.Org
		if err := s.Orgs().FindOne(ctx, bson.D{{Key: "_id", Value: id}}).Decode(&o); err != nil || o.Name != "second" {
			t.Fatalf("%v %+v", err, o)
		}
	})

	t.Run("gives up after 3 attempts with ErrVersionConflict", func(t *testing.T) {
		var attempts atomic.Int32
		err := s.RunTx(ctx, func(txCtx context.Context) error {
			attempts.Add(1)
			return forceConflict(t, s, txCtx, id)
		})
		if !errors.Is(err, store.ErrVersionConflict) {
			t.Fatalf("err = %v", err)
		}
		if attempts.Load() != store.MaxTxAttempts || store.MaxTxAttempts != 3 {
			t.Fatalf("attempts = %d", attempts.Load())
		}
	})
}

func TestRunTxDoesNotRetryDuplicateKey(t *testing.T) {
	s := testutil.NewStore(t)
	ctx := context.Background()
	if _, err := s.Orgs().InsertOne(ctx, store.Org{ID: store.NewID(), Key: "dup", Name: "n", Version: 1}); err != nil {
		t.Fatal(err)
	}
	var attempts int
	err := s.RunTx(ctx, func(ctx context.Context) error {
		attempts++
		_, err := s.Orgs().InsertOne(ctx, store.Org{ID: store.NewID(), Key: "dup", Name: "n", Version: 1})
		return err
	})
	if !store.IsDuplicateKey(err) || errors.Is(err, store.ErrVersionConflict) || attempts != 1 {
		t.Fatalf("err=%v attempts=%d", err, attempts)
	}
	var we mongo.WriteException
	if !errors.As(err, &we) {
		t.Fatalf("original driver error not preserved: %T", err)
	}
}
