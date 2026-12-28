package store

import (
	"context"
	"fmt"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// EnsureIndexes creates every index the service requires. It is
// idempotent and safe to call on every start.
func (s *Store) EnsureIndexes(ctx context.Context) error {
	specs := []struct {
		coll   *mongo.Collection
		models []mongo.IndexModel
	}{
		{s.Orgs(), []mongo.IndexModel{
			{Keys: bson.D{{Key: "key", Value: 1}}, Options: options.Index().SetUnique(true).SetName("key_unique")},
		}},
		{s.Projects(), []mongo.IndexModel{
			{Keys: bson.D{{Key: "orgId", Value: 1}, {Key: "key", Value: 1}}, Options: options.Index().SetUnique(true).SetName("orgId_key_unique")},
			{Keys: bson.D{{Key: "prefixLower", Value: 1}}, Options: options.Index().SetUnique(true).SetName("prefixLower_unique")},
		}},
		{s.PrefixAliases(), []mongo.IndexModel{
			{Keys: bson.D{{Key: "prefixLower", Value: 1}}, Options: options.Index().SetUnique(true).SetName("prefixLower_unique")},
		}},
		{s.Items(), []mongo.IndexModel{
			{Keys: bson.D{{Key: "projectId", Value: 1}, {Key: "code", Value: 1}}, Options: options.Index().SetUnique(true).SetName("projectId_code_unique")},
			{Keys: bson.D{{Key: "projectId", Value: 1}, {Key: "parentId", Value: 1}}, Options: options.Index().SetName("projectId_parentId")},
		}},
		{s.Bindings(), []mongo.IndexModel{
			{Keys: bson.D{{Key: "scopeType", Value: 1}, {Key: "scopeId", Value: 1}, {Key: "subjectType", Value: 1}, {Key: "subject", Value: 1}},
				Options: options.Index().SetUnique(true).SetName("scope_subject_unique")},
			{Keys: bson.D{{Key: "subjectType", Value: 1}, {Key: "subject", Value: 1}}, Options: options.Index().SetName("subject")},
		}},
		{s.Materials(), []mongo.IndexModel{
			{Keys: bson.D{{Key: "nameLower", Value: 1}}, Options: options.Index().SetUnique(true).SetName("nameLower_unique")},
		}},
		{s.BOMDrafts(), []mongo.IndexModel{
			{Keys: bson.D{{Key: "projectId", Value: 1}}, Options: options.Index().SetUnique(true).SetName("projectId_unique")},
		}},
		{s.BOMLines(), []mongo.IndexModel{
			{Keys: bson.D{{Key: "projectId", Value: 1}, {Key: "parentItemId", Value: 1}, {Key: "childKind", Value: 1}, {Key: "childId", Value: 1}},
				Options: options.Index().SetUnique(true).SetName("projectId_parentItemId_childKind_childId_unique")},
			{Keys: bson.D{{Key: "projectId", Value: 1}, {Key: "childKind", Value: 1}, {Key: "childId", Value: 1}},
				Options: options.Index().SetName("projectId_childKind_childId")},
		}},
		{s.CustomParts(), []mongo.IndexModel{
			{Keys: bson.D{{Key: "projectId", Value: 1}}, Options: options.Index().SetName("projectId")},
		}},
		{s.BOMOverrides(), []mongo.IndexModel{
			{Keys: bson.D{{Key: "projectId", Value: 1}, {Key: "targetKind", Value: 1}, {Key: "targetId", Value: 1}},
				Options: options.Index().SetUnique(true).SetName("projectId_targetKind_targetId_unique")},
		}},
		{s.SpareRules(), []mongo.IndexModel{
			{Keys: bson.D{{Key: "projectId", Value: 1}, {Key: "targetKind", Value: 1}, {Key: "targetId", Value: 1}},
				Options: options.Index().SetUnique(true).SetName("projectId_targetKind_targetId_unique")},
		}},
		{s.PartbookCache(), []mongo.IndexModel{
			{Keys: bson.D{{Key: "partbookId", Value: 1}}, Options: options.Index().SetUnique(true).SetName("partbookId_unique")},
		}},
		{s.BOMReleases(), []mongo.IndexModel{
			{Keys: bson.D{{Key: "projectId", Value: 1}, {Key: "major", Value: 1}, {Key: "minor", Value: 1}}, Options: options.Index().SetUnique(true).SetName("projectId_major_minor_unique")},
		}},
		{s.BOMShareLinks(), []mongo.IndexModel{
			{Keys: bson.D{{Key: "tokenHash", Value: 1}}, Options: options.Index().SetUnique(true).SetName("tokenHash_unique")},
			{Keys: bson.D{{Key: "releaseId", Value: 1}}, Options: options.Index().SetUnique(true).SetName("releaseId_unique")},
		}},
		{s.Users(), []mongo.IndexModel{
			{Keys: bson.D{{Key: "searchNames", Value: 1}}, Options: options.Index().SetName("searchNames")},
		}},
	}
	for _, sp := range specs {
		if _, err := sp.coll.Indexes().CreateMany(ctx, sp.models); err != nil {
			return fmt.Errorf("create indexes on %s: %w", sp.coll.Name(), err)
		}
	}
	return nil
}
