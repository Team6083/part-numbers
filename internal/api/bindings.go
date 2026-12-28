package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/part-numbers/internal/audit"
	"github.com/team6083/part-numbers/internal/auth"
	"github.com/team6083/part-numbers/internal/authz"
	"github.com/team6083/part-numbers/internal/httpx"
	"github.com/team6083/part-numbers/internal/store"
)

// Org and project bindings share one implementation; only the way the scope
// is resolved and authorized differs.

func init() {
	register(func(mux *httpx.Mux, a *App) {
		org := a.orgScope
		proj := a.projectScope
		mux.HandleFunc("GET "+apiPrefix+"/orgs/{org}/bindings", a.handle(a.listBindings(org)))
		mux.HandleFunc("POST "+apiPrefix+"/orgs/{org}/bindings", a.handle(a.createBinding(org)))
		mux.HandleFunc("PATCH "+apiPrefix+"/orgs/{org}/bindings/{bindingId}", a.handle(a.updateBinding(org)))
		mux.HandleFunc("DELETE "+apiPrefix+"/orgs/{org}/bindings/{bindingId}", a.handle(a.deleteBinding(org)))
		mux.HandleFunc("GET "+apiPrefix+"/projects/{org}/{proj}/bindings", a.handle(a.listBindings(proj)))
		mux.HandleFunc("POST "+apiPrefix+"/projects/{org}/{proj}/bindings", a.handle(a.createBinding(proj)))
		mux.HandleFunc("PATCH "+apiPrefix+"/projects/{org}/{proj}/bindings/{bindingId}", a.handle(a.updateBinding(proj)))
		mux.HandleFunc("DELETE "+apiPrefix+"/projects/{org}/{proj}/bindings/{bindingId}", a.handle(a.deleteBinding(proj)))
	})
}

// bindingScope is an authorized scope that bindings hang on.
type bindingScope struct {
	Principal *auth.Principal
	Type      string // store.ScopeOrg or store.ScopeProject
	ID        string
	Key       string // "<org>" or "<org>/<proj>"
	Location  string // collection URL of the bindings
}

type scopeResolver func(r *http.Request) (*bindingScope, error)

func (a *App) orgScope(r *http.Request) (*bindingScope, error) {
	acc, err := a.OrgAccess(r, OrgManageMembers)
	if err != nil {
		return nil, err
	}
	if isWrite(r) {
		if err := requireActive(acc.Org); err != nil {
			return nil, err
		}
	}
	return &bindingScope{Principal: acc.Principal, Type: store.ScopeOrg, ID: acc.Org.ID, Key: acc.Org.Key,
		Location: apiPrefix + "/orgs/" + acc.Org.Key + "/bindings"}, nil
}

func (a *App) projectScope(r *http.Request) (*bindingScope, error) {
	acc, err := a.ProjectAccess(r, authz.CoreManageMembers, false)
	if err != nil {
		return nil, err
	}
	key := acc.Org.Key + "/" + acc.Project.Key
	return &bindingScope{Principal: acc.Principal, Type: store.ScopeProject, ID: acc.Project.ID, Key: key,
		Location: apiPrefix + "/projects/" + key + "/bindings"}, nil
}

func (s *bindingScope) filter() bson.M { return bson.M{"scopeType": s.Type, "scopeId": s.ID} }

func (a *App) listBindings(resolve scopeResolver) handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		sc, err := resolve(r)
		if err != nil {
			return err
		}
		page, aerr := httpx.ParsePage(r, maxPageLimit)
		if aerr != nil {
			return aerr
		}
		bs, next, err := pageByID(r.Context(), a.Store.Bindings(), sc.filter(), page, func(b *store.Binding) string { return b.ID })
		if err != nil {
			return err
		}
		views := a.bindingViews(r.Context(), sc.Key, bs)
		httpx.WriteJSON(w, http.StatusOK, httpx.NewPaged(views, next))
		return nil
	}
}

type bindingCreate struct {
	SubjectType string   `json:"subjectType"`
	Subject     string   `json:"subject"`
	Roles       []string `json:"roles"`
}

// rolesError validates the roles of a binding: at least one, all known, none
// twice.
func rolesError(keys []string) *httpx.FieldError {
	if len(keys) == 0 {
		return &httpx.FieldError{Field: "roles", Code: httpx.FieldRequired, Message: "At least one role is required."}
	}
	// RoleKeys drops unknown and repeated keys.
	if len(authz.RoleKeys(keys)) != len(keys) {
		var all []string
		for _, r := range authz.Roles() {
			all = append(all, r.Key)
		}
		return &httpx.FieldError{Field: "roles", Code: httpx.FieldInvalid,
			Message: "Each role must be one of " + strings.Join(all, ", ") + ", and listed once."}
	}
	return nil
}

// subjectErrors validates the subject for its type, including that a user
// subject exists in the users collection.
func (a *App) subjectErrors(ctx context.Context, in bindingCreate) (*httpx.FieldError, error) {
	switch in.SubjectType {
	case store.SubjectGroup, store.SubjectRealmRole, store.SubjectClientRole, store.SubjectUser:
	case "":
		return &httpx.FieldError{Field: "subjectType", Code: httpx.FieldRequired, Message: "Field is required."}, nil
	default:
		return &httpx.FieldError{Field: "subjectType", Code: httpx.FieldInvalid, Message: "Must be group, realm_role, client_role or user."}, nil
	}
	if fe := httpx.CheckName("subject", in.Subject, 1, 255); fe != nil {
		return fe, nil
	}
	switch in.SubjectType {
	case store.SubjectGroup:
		if !strings.HasPrefix(in.Subject, "/") {
			return &httpx.FieldError{Field: "subject", Code: httpx.FieldInvalid, Message: "A group must be a full path starting with '/'."}, nil
		}
	case store.SubjectClientRole:
		c, role, ok := strings.Cut(in.Subject, ":")
		if !ok || c == "" || role == "" {
			return &httpx.FieldError{Field: "subject", Code: httpx.FieldInvalid, Message: "A client role must be '<client>:<role>'."}, nil
		}
	case store.SubjectUser:
		if _, err := a.users.Get(ctx, in.Subject); err != nil {
			if errors.Is(err, auth.ErrUserNotFound) {
				return &httpx.FieldError{Field: "subject", Code: httpx.FieldNotFound, Message: "No user with this sub has signed in."}, nil
			}
			return nil, err
		}
	}
	return nil, nil
}

func (a *App) createBinding(resolve scopeResolver) handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		sc, err := resolve(r)
		if err != nil {
			return err
		}
		var in bindingCreate
		if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
			return aerr
		}
		var fe httpx.FieldErrors
		sfe, err := a.subjectErrors(r.Context(), in)
		if err != nil {
			return err
		}
		fe.Add(sfe)
		fe.Add(rolesError(in.Roles))
		if aerr := fe.Err(); aerr != nil {
			return aerr
		}
		b := store.Binding{
			ID: store.NewID(), ScopeType: sc.Type, ScopeID: sc.ID, SubjectType: in.SubjectType, Subject: in.Subject,
			Roles: authz.RoleKeys(in.Roles), CreatedBy: actorOf(sc.Principal), Version: 1, CreatedAt: now(),
		}
		if _, err := a.Store.Bindings().InsertOne(r.Context(), &b); err != nil {
			return mapDup(err, map[string]*httpx.APIError{"scope_subject_unique": httpx.Conflict("binding_exists",
				"A binding for this subject already exists; use PATCH to change its roles.")})
		}
		views := a.bindingViews(r.Context(), sc.Key, []store.Binding{b})
		a.Audit.Log(r.Context(), audit.Entry{
			Actor: sc.Principal.Sub, Action: "binding_create", ObjectType: "binding", ObjectID: b.ID,
			Changes: []audit.Change{
				{Field: "scope", From: nil, To: sc.Type + ":" + sc.Key},
				{Field: "subjectType", From: nil, To: b.SubjectType},
				{Field: "subject", From: nil, To: b.Subject},
				{Field: "roles", From: nil, To: b.Roles},
			},
		})
		writeCreated(w, sc.Location+"/"+b.ID, b.Version, views[0])
		return nil
	}
}

// loadBinding finds a binding of the scope; others are 404.
func (a *App) loadBinding(ctx context.Context, sc *bindingScope, id string) (*store.Binding, error) {
	f := sc.filter()
	f["_id"] = id
	var b store.Binding
	if err := a.Store.Bindings().FindOne(ctx, f).Decode(&b); err != nil {
		if isNoDocs(err) {
			return nil, httpx.NotFound("Not found.")
		}
		return nil, err
	}
	return &b, nil
}

type bindingUpdate struct {
	Roles []string `json:"roles"`
}

func (a *App) updateBinding(resolve scopeResolver) handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		sc, err := resolve(r)
		if err != nil {
			return err
		}
		b, err := a.loadBinding(r.Context(), sc, r.PathValue("bindingId"))
		if err != nil {
			return err
		}
		if aerr := httpx.CheckIfMatch(r, b.Version); aerr != nil {
			return aerr
		}
		var in bindingUpdate
		if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
			return aerr
		}
		var fe httpx.FieldErrors
		fe.Add(rolesError(in.Roles))
		if aerr := fe.Err(); aerr != nil {
			return aerr
		}
		// The list replaces the old one; the order it is sent in does not matter.
		if roles := authz.RoleKeys(in.Roles); !slices.Equal(roles, listedRoles(b.Roles)) {
			res, err := a.Store.Bindings().UpdateOne(r.Context(), bson.M{"_id": b.ID, "version": b.Version},
				bson.M{"$set": bson.M{"roles": roles}, "$inc": bson.M{"version": 1}})
			if err != nil {
				return err
			}
			if res.MatchedCount == 0 {
				return httpx.VersionConflict()
			}
			a.Audit.Log(r.Context(), audit.Entry{
				Actor: sc.Principal.Sub, Action: "binding_update", ObjectType: "binding", ObjectID: b.ID,
				Changes: []audit.Change{{Field: "roles", From: b.Roles, To: roles}},
			})
			b.Roles, b.Version = roles, b.Version+1
		}
		views := a.bindingViews(r.Context(), sc.Key, []store.Binding{*b})
		writeVersioned(w, http.StatusOK, b.Version, views[0])
		return nil
	}
}

func (a *App) deleteBinding(resolve scopeResolver) handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		sc, err := resolve(r)
		if err != nil {
			return err
		}
		b, err := a.loadBinding(r.Context(), sc, r.PathValue("bindingId"))
		if err != nil {
			return err
		}
		if aerr := httpx.CheckIfMatch(r, b.Version); aerr != nil {
			return aerr
		}
		res, err := a.Store.Bindings().DeleteOne(r.Context(), bson.M{"_id": b.ID, "version": b.Version})
		if err != nil {
			return err
		}
		if res.DeletedCount == 0 {
			return httpx.VersionConflict()
		}
		a.Audit.Log(r.Context(), audit.Entry{
			Actor: sc.Principal.Sub, Action: "binding_delete", ObjectType: "binding", ObjectID: b.ID,
			Changes: []audit.Change{
				{Field: "scope", From: sc.Type + ":" + sc.Key, To: nil},
				{Field: "subjectType", From: b.SubjectType, To: nil},
				{Field: "subject", From: b.Subject, To: nil},
				{Field: "roles", From: b.Roles, To: nil},
			},
		})
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
}
