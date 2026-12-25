// Package store owns the MongoDB connection, the document types, the indexes
// and the transaction runner.
//
// IDs: every document's _id is an opaque string, the hex form of a freshly
// generated MongoDB ObjectID (see NewID). ObjectIDs are unique across
// processes without coordination and sort roughly by creation time. The API
// exposes the same string as "id"; clients must treat it as opaque.
package store

import (
	"context"
	"fmt"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
)

// Collection names.
const (
	CollOrgs          = "orgs"
	CollProjects      = "projects"
	CollPrefixAliases = "prefixAliases"
	CollItems         = "items"
	CollBindings      = "bindings"
	CollUsers         = "users"
	CollMaterials     = "materials"
	CollBOMDrafts     = "bomDrafts"
	CollBOMLines      = "bomLines"
	CollCustomParts   = "customParts"
	CollBOMOverrides  = "bomOverrides"
	CollSpareRules    = "spareRules"
	CollPartbookCache = "partbookCache"
	CollBOMReleases   = "bomReleases"
	CollBOMShareLinks = "bomShareLinks"
)

// Store is a handle on one MongoDB database.
type Store struct {
	client *mongo.Client
	db     *mongo.Database
}

// Connect creates a client for uri and selects database dbName. It does not
// contact the server; use Ping to verify the connection.
func Connect(ctx context.Context, uri, dbName string) (*Store, error) {
	client, err := mongo.Connect(options.Client().ApplyURI(uri))
	if err != nil {
		return nil, fmt.Errorf("mongo connect: %w", err)
	}
	return &Store{client: client, db: client.Database(dbName)}, nil
}

// Client returns the underlying client.
func (s *Store) Client() *mongo.Client { return s.client }

// DB returns the selected database.
func (s *Store) DB() *mongo.Database { return s.db }

// Name returns the database name.
func (s *Store) Name() string { return s.db.Name() }

func (s *Store) Orgs() *mongo.Collection          { return s.db.Collection(CollOrgs) }
func (s *Store) Projects() *mongo.Collection      { return s.db.Collection(CollProjects) }
func (s *Store) PrefixAliases() *mongo.Collection { return s.db.Collection(CollPrefixAliases) }
func (s *Store) Items() *mongo.Collection         { return s.db.Collection(CollItems) }
func (s *Store) Bindings() *mongo.Collection      { return s.db.Collection(CollBindings) }
func (s *Store) Users() *mongo.Collection         { return s.db.Collection(CollUsers) }
func (s *Store) Materials() *mongo.Collection     { return s.db.Collection(CollMaterials) }
func (s *Store) BOMDrafts() *mongo.Collection     { return s.db.Collection(CollBOMDrafts) }
func (s *Store) BOMLines() *mongo.Collection      { return s.db.Collection(CollBOMLines) }
func (s *Store) CustomParts() *mongo.Collection   { return s.db.Collection(CollCustomParts) }
func (s *Store) BOMOverrides() *mongo.Collection  { return s.db.Collection(CollBOMOverrides) }
func (s *Store) SpareRules() *mongo.Collection    { return s.db.Collection(CollSpareRules) }

func (s *Store) BOMReleases() *mongo.Collection { return s.db.Collection(CollBOMReleases) }

func (s *Store) BOMShareLinks() *mongo.Collection { return s.db.Collection(CollBOMShareLinks) }

func (s *Store) PartbookCache() *mongo.Collection { return s.db.Collection(CollPartbookCache) }

// Ping checks that the primary is reachable.
func (s *Store) Ping(ctx context.Context) error {
	return s.client.Ping(ctx, readpref.Primary())
}

// Close disconnects the client.
func (s *Store) Close(ctx context.Context) error { return s.client.Disconnect(ctx) }

// NewID returns a new opaque document id.
func NewID() string { return bson.NewObjectID().Hex() }
