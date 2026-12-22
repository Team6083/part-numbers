// Package testutil provides the shared test infrastructure: a MongoDB replica
// set started with testcontainers, an in-process OIDC issuer that signs test
// tokens, and a test configuration.
//
// Packages that need MongoDB add
//
//	func TestMain(m *testing.M) { testutil.TestMain(m) }
//
// and call NewStore(t) in each test. The container starts lazily on the first
// NewStore call, is shared by all tests of the package binary, and is removed
// when the tests finish. Each NewStore call gets its own fresh database.
//
// testutil imports store and config, so tests of those two packages must be
// external test packages (package store_test).
package testutil

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	tcmongo "github.com/testcontainers/testcontainers-go/modules/mongodb"

	"github.com/team6083/part-numbers/internal/store"
)

// MongoImage is the MongoDB version used by tests.
const MongoImage = "mongo:8"

var (
	mongoOnce sync.Once
	mongoURI  string
	mongoErr  error
	mongoCtr  *tcmongo.MongoDBContainer
	dbCounter atomic.Int64
)

// TestMain runs the package's tests and then removes the shared MongoDB
// container. Use it from a package's TestMain.
func TestMain(m *testing.M) { TestMainWith(m, nil) }

// TestMainWith is TestMain with a hook that sees the exit code after the tests
// ran (before the container is removed) and returns the code to exit with.
func TestMainWith(m *testing.M, after func(code int) int) {
	code := m.Run()
	if after != nil {
		code = after(code)
	}
	if mongoCtr != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		_ = testcontainers.TerminateContainer(mongoCtr, testcontainers.StopContext(ctx))
		cancel()
	}
	os.Exit(code)
}

// MongoURI returns the connection string (without a database path) of the
// shared MongoDB replica set, starting it on first use. Setting TEST_MONGO_URI
// uses an existing replica set instead of starting a container.
func MongoURI(tb testing.TB) string {
	tb.Helper()
	mongoOnce.Do(func() {
		if v := os.Getenv("TEST_MONGO_URI"); v != "" {
			mongoURI = v
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		// MongoDB recommends nofile 64000; with too low a limit tests that
		// create many databases can crash it (standard section 10).
		ulimit := testcontainers.WithHostConfigModifier(func(hc *container.HostConfig) {
			hc.Ulimits = append(hc.Ulimits, &container.Ulimit{Name: "nofile", Soft: 64000, Hard: 64000})
		})
		c, err := tcmongo.Run(ctx, MongoImage, tcmongo.WithReplicaSet("rs0"), ulimit)
		mongoCtr = c
		if err != nil {
			mongoErr = err
			return
		}
		uri, err := c.ConnectionString(ctx)
		if err != nil {
			mongoErr = err
			return
		}
		// The replica set member advertises the container IP; connect to the
		// published port directly instead of following the topology.
		u, err := url.Parse(uri)
		if err != nil {
			mongoErr = err
			return
		}
		q := u.Query()
		q.Del("replicaSet")
		q.Set("directConnection", "true")
		u.RawQuery = q.Encode()
		mongoURI = u.String()
	})
	if mongoErr != nil {
		tb.Fatalf("start MongoDB test container: %v", mongoErr)
	}
	return mongoURI
}

// NewStore connects to the shared replica set using a fresh, uniquely named
// database, creates the indexes, and drops the database when the test ends.
func NewStore(tb testing.TB) *store.Store {
	tb.Helper()
	base := MongoURI(tb)
	dbName := fmt.Sprintf("pn_test_%d_%d", time.Now().UnixNano(), dbCounter.Add(1))
	ctx := context.Background()
	s, err := store.Connect(ctx, base, dbName)
	if err != nil {
		tb.Fatalf("connect: %v", err)
	}
	tb.Cleanup(func() {
		cctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_ = s.DB().Drop(cctx)
		_ = s.Close(cctx)
	})
	pctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := s.Ping(pctx); err != nil {
		tb.Fatalf("ping: %v", err)
	}
	if err := s.EnsureIndexes(pctx); err != nil {
		tb.Fatalf("ensure indexes: %v", err)
	}
	return s
}
