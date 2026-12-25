package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/part-numbers/internal/auth"
	"github.com/team6083/part-numbers/internal/httpx"
	"github.com/team6083/part-numbers/internal/partbook"
	"github.com/team6083/part-numbers/internal/scheme"
	"github.com/team6083/part-numbers/internal/store"
)

// App bundles the dependencies with the helpers every handler file shares.
// Handlers are methods of App registered from init functions via register.
type App struct {
	Deps
	users *auth.Users
	// treeLocks serializes tree changes per project inside this process,
	// see treeTx.
	treeLocks keyedLock
}

func newApp(d Deps) *App {
	if d.Schemes == nil {
		d.Schemes = scheme.Default()
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.Partbook == nil {
		var o partbook.Options
		if c := d.Config; c != nil {
			o = partbook.Options{
				BaseURL: c.PartbookBaseURL, Issuer: c.OIDCIssuer, ClientID: c.ServiceClientID,
				ClientSecret: c.ServiceClientSecret, Timeout: c.PartbookTimeout,
			}
		}
		d.Partbook = partbook.New(o)
	}
	a := &App{Deps: d}
	if d.Store != nil {
		a.users = auth.NewUsers(d.Store)
	}
	return a
}

// handler is an HTTP handler that reports failures by returning an error.
type handler func(w http.ResponseWriter, r *http.Request) error

// handle adapts h to http.HandlerFunc. A returned *httpx.APIError (anywhere in
// the chain) is sent as is; store.ErrVersionConflict becomes 412
// version_conflict; auth failures map through auth.AsAPIError; anything else
// is logged at error level and answered with 500 internal_error.
func (a *App) handle(h handler) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := h(w, r); err != nil {
			a.fail(w, r, err)
		}
	}
}

func (a *App) fail(w http.ResponseWriter, r *http.Request, err error) {
	var ae *httpx.APIError
	var authErr *auth.Error
	switch {
	case errors.As(err, &ae):
	case errors.As(err, &authErr):
		ae = authErr.APIError()
	case errors.Is(err, store.ErrVersionConflict):
		ae = httpx.VersionConflict()
	default:
		a.Logger.LogAttrs(r.Context(), slog.LevelError, "unhandled error",
			slog.String("error", err.Error()),
			slog.String("request_id", httpx.RequestID(r.Context())))
		ae = httpx.Internal()
	}
	httpx.WriteError(w, ae)
}

// now is the timestamp for new and updated documents: UTC, millisecond
// precision (what MongoDB stores), so a response matches a later read.
func now() time.Time { return time.Now().UTC().Truncate(time.Millisecond) }

func actorOf(p *auth.Principal) store.Actor {
	if p == nil {
		return store.Actor{}
	}
	return store.Actor{ID: p.Sub, Name: p.Name}
}

// writeVersioned sends a resource with its strong ETag.
func writeVersioned(w http.ResponseWriter, status int, version int64, body any) {
	httpx.SetETag(w, version)
	httpx.WriteJSON(w, status, body)
}

// writeCreated sends 201 with Location and ETag.
func writeCreated(w http.ResponseWriter, location string, version int64, body any) {
	w.Header().Set("Location", location)
	writeVersioned(w, http.StatusCreated, version, body)
}

const apiPrefix = "/api/v1"

// mapDup converts a duplicate-key error into the business error registered
// for the violated index (matched by index name in the error text). Errors
// that are not duplicate-key errors, and duplicates on unlisted indexes (which
// should never happen), are returned unchanged and end up as 500 with an error
// log.
func mapDup(err error, byIndex map[string]*httpx.APIError) error {
	if err == nil || !store.IsDuplicateKey(err) {
		return err
	}
	msg := err.Error()
	for idx, ae := range byIndex {
		if strings.Contains(msg, idx) {
			return ae
		}
	}
	return err
}

func errKeyTaken() *httpx.APIError {
	return httpx.Conflict("key_taken", "The key is already in use.")
}
func errPrefixTaken() *httpx.APIError {
	return httpx.Conflict("prefix_taken", "The prefix is already used by another project.")
}

func errOrgArchived() *httpx.APIError {
	return httpx.Conflict("org_archived", "The organization is archived; nothing in it can be changed.")
}

func isNoDocs(err error) bool { return errors.Is(err, mongo.ErrNoDocuments) }

// pageByID reads one page of documents ordered by _id (ascending). The cursor
// holds the last _id of the previous page. filter may be empty.
func pageByID[T any](ctx context.Context, coll *mongo.Collection, filter bson.M, p httpx.Page, id func(*T) string) ([]T, string, error) {
	var c struct {
		After string `json:"after"`
	}
	f := filter
	ok, aerr := httpx.DecodeCursor(p.Cursor, &c)
	if aerr != nil {
		return nil, "", aerr
	}
	if ok {
		f = bson.M{"$and": bson.A{filter, bson.M{"_id": bson.M{"$gt": c.After}}}}
	}
	cur, err := coll.Find(ctx, f, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}).SetLimit(int64(p.Limit+1)))
	if err != nil {
		return nil, "", err
	}
	var items []T
	if err := cur.All(ctx, &items); err != nil {
		return nil, "", err
	}
	next := ""
	if len(items) > p.Limit {
		items = items[:p.Limit]
		c.After = id(&items[len(items)-1])
		next = httpx.EncodeCursor(c)
	}
	return items, next, nil
}

// maxPageLimit is the cursor-paged list cap (openapi: Limit maximum).
const maxPageLimit = 100
