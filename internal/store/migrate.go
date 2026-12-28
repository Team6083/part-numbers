package store

import (
	"context"
	"errors"
	"fmt"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

const (
	codeNamespaceNotFound = 26
	codeIndexNotFound     = 27
)

// MigrateReleaseNumbers converts BOM releases and drafts that number releases
// 1, 2, 3 (releaseNo, nextReleaseNo) to major and minor numbers: release n
// becomes n.0. Call it before EnsureIndexes, whose unique index needs the new
// fields. It changes only what is not converted yet, so it is safe to call on
// every start, by several instances at once, and after an interrupted run.
func (s *Store) MigrateReleaseNumbers(ctx context.Context) error {
	// The old index goes first: converted releases have no releaseNo, and two
	// of them in one project would be duplicates in it.
	err := s.BOMReleases().Indexes().DropOne(ctx, "projectId_releaseNo_unique")
	var ce mongo.CommandError
	if err != nil && (!errors.As(err, &ce) || (ce.Code != codeIndexNotFound && ce.Code != codeNamespaceNotFound)) {
		return fmt.Errorf("drop the old release number index: %w", err)
	}
	_, err = s.BOMDrafts().UpdateMany(ctx,
		bson.M{"nextReleaseNo": bson.M{"$exists": true}, "lastMajor": bson.M{"$exists": false}},
		mongo.Pipeline{
			{{Key: "$set", Value: bson.M{"lastMajor": bson.M{"$subtract": bson.A{"$nextReleaseNo", 1}}, "lastMinor": 0}}},
			{{Key: "$unset", Value: "nextReleaseNo"}},
		})
	if err != nil {
		return fmt.Errorf("convert drafts: %w", err)
	}
	_, err = s.BOMReleases().UpdateMany(ctx,
		bson.M{"releaseNo": bson.M{"$exists": true}, "major": bson.M{"$exists": false}},
		mongo.Pipeline{
			{{Key: "$set", Value: bson.M{"major": "$releaseNo", "minor": 0}}},
			{{Key: "$unset", Value: "releaseNo"}},
		})
	if err != nil {
		return fmt.Errorf("convert releases: %w", err)
	}
	return nil
}

// MigrateBindingRoles converts bindings that name a single role (role) to a
// list of roles (roles). The version of a binding stays: what it grants does
// not change. It changes only what is not converted yet, one document at a
// time, so it is safe to call on every start, by several instances at once,
// and after an interrupted run.
func (s *Store) MigrateBindingRoles(ctx context.Context) error {
	_, err := s.Bindings().UpdateMany(ctx,
		bson.M{"role": bson.M{"$exists": true}},
		mongo.Pipeline{
			{{Key: "$set", Value: bson.M{"roles": bson.A{"$role"}}}},
			{{Key: "$unset", Value: "role"}},
		})
	if err != nil {
		return fmt.Errorf("convert bindings: %w", err)
	}
	return nil
}
