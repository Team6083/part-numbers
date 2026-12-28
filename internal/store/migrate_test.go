package store_test

import (
	"context"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/part-numbers/internal/store"
	"github.com/team6083/part-numbers/internal/testutil"
)

func TestMigrateReleaseNumbers(t *testing.T) {
	s := testutil.NewStore(t)
	ctx := context.Background()
	migrate := func() {
		t.Helper()
		if err := s.MigrateReleaseNumbers(ctx); err != nil {
			t.Fatal(err)
		}
		if err := s.EnsureIndexes(ctx); err != nil {
			t.Fatal(err)
		}
	}
	migrate() // nothing to do

	// The collections as the older version left them.
	if err := s.BOMReleases().Drop(ctx); err != nil {
		t.Fatal(err)
	}
	migrate() // no old index
	if err := s.BOMReleases().Drop(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BOMReleases().Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "projectId", Value: 1}, {Key: "releaseNo", Value: 1}},
		Options: options.Index().SetUnique(true).SetName("projectId_releaseNo_unique"),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BOMReleases().InsertMany(ctx, []any{
		bson.M{"_id": "p1r1", "projectId": "p1", "releaseNo": 1, "label": "first", "version": 3},
		bson.M{"_id": "p1r2", "projectId": "p1", "releaseNo": 2},
		bson.M{"_id": "p2r1", "projectId": "p2", "releaseNo": 1},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BOMDrafts().InsertMany(ctx, []any{
		bson.M{"_id": "d1", "projectId": "p1", "nextReleaseNo": 3, "version": 7},
		bson.M{"_id": "d2", "projectId": "p2", "nextReleaseNo": 2, "version": 1},
		bson.M{"_id": "d3", "projectId": "p3", "nextReleaseNo": 1, "version": 1},
		// Converted by an earlier, interrupted run and released since.
		bson.M{"_id": "d4", "projectId": "p4", "lastMajor": 2, "lastMinor": 1, "version": 1},
	}); err != nil {
		t.Fatal(err)
	}

	for range 2 {
		migrate()
		for id, want := range map[string]int{"p1r1": 1, "p1r2": 2, "p2r1": 1} {
			var r store.BOMRelease
			if err := s.BOMReleases().FindOne(ctx, bson.M{"_id": id}).Decode(&r); err != nil || r.Major != want || r.Minor != 0 {
				t.Fatalf("%s: %v %+v", id, err, r)
			}
			if id == "p1r1" && (r.Label != "first" || r.Version != 3) {
				t.Fatalf("other fields changed: %+v", r)
			}
		}
		for id, want := range map[string][2]int{"d1": {2, 0}, "d2": {1, 0}, "d3": {0, 0}, "d4": {2, 1}} {
			var d store.BOMDraft
			if err := s.BOMDrafts().FindOne(ctx, bson.M{"_id": id}).Decode(&d); err != nil || d.LastMajor != want[0] || d.LastMinor != want[1] {
				t.Fatalf("%s: %v %+v", id, err, d)
			}
		}
		for _, c := range []*mongo.Collection{s.BOMReleases(), s.BOMDrafts()} {
			n, err := c.CountDocuments(ctx, bson.M{"$or": bson.A{
				bson.M{"releaseNo": bson.M{"$exists": true}}, bson.M{"nextReleaseNo": bson.M{"$exists": true}},
			}})
			if err != nil || n != 0 {
				t.Fatalf("%s: %d old documents, %v", c.Name(), n, err)
			}
		}
	}

	// The new index is in place: 1.1 is free, a second 1.0 is not.
	if _, err := s.BOMReleases().InsertOne(ctx, bson.M{"projectId": "p1", "major": 1, "minor": 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.BOMReleases().InsertOne(ctx, bson.M{"projectId": "p1", "major": 1, "minor": 0}); !store.IsDuplicateKey(err) {
		t.Fatalf("duplicate number: %v", err)
	}
}
