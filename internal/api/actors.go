package api

import (
	"context"
	"log/slog"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/part-numbers/internal/auth"
	"github.com/team6083/part-numbers/internal/store"
)

// actorView is an actor in a response: the name stored when it acted, and the
// name profile the user has now.
type actorView struct {
	ID      string            `json:"id"`
	Name    string            `json:"name"`
	Profile store.NameProfile `json:"profile,omitempty"`
}

// knownUsers are users by id. Users that are not stored are missing.
type knownUsers map[string]store.User

func (us knownUsers) actor(a store.Actor) actorView {
	return actorView{ID: a.ID, Name: a.Name, Profile: us[a.ID].Profile}
}

// actorFor returns nil for anonymous callers, who do not see actors.
func (us knownUsers) actorFor(p *auth.Principal, a store.Actor) *actorView {
	if p.IsAnonymous() {
		return nil
	}
	v := us.actor(a)
	return &v
}

// usersByID reads the names and profiles of users with a single query. A
// failure is only logged and gives no users: responses fall back on the stored
// names and ids, and the caller may already have committed a write.
func (a *App) usersByID(ctx context.Context, ids []string) knownUsers {
	seen := map[string]bool{"": true}
	in := bson.A{}
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			in = append(in, id)
		}
	}
	if len(in) == 0 {
		return nil
	}
	var us []store.User
	cur, err := a.Store.Users().Find(ctx, bson.M{"_id": bson.M{"$in": in}},
		options.Find().SetProjection(bson.M{"name": 1, "profile": 1}))
	if err == nil {
		err = cur.All(ctx, &us)
	}
	if err != nil {
		a.Logger.WarnContext(ctx, "reading user profiles failed", slog.String("error", err.Error()))
		return nil
	}
	out := make(knownUsers, len(us))
	for _, u := range us {
		out[u.ID] = u
	}
	return out
}

// actorUsers reads the users behind actors for a response to p; see usersByID.
func (a *App) actorUsers(ctx context.Context, p *auth.Principal, actors ...store.Actor) knownUsers {
	if p.IsAnonymous() {
		return nil
	}
	ids := make([]string, len(actors))
	for i := range actors {
		ids[i] = actors[i].ID
	}
	return a.usersByID(ctx, ids)
}
