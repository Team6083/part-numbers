package api

import (
	"context"
	"net/http"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/part-numbers/internal/audit"
	"github.com/team6083/part-numbers/internal/authz"
	"github.com/team6083/part-numbers/internal/httpx"
	"github.com/team6083/part-numbers/internal/numbering"
	"github.com/team6083/part-numbers/internal/scheme"
	"github.com/team6083/part-numbers/internal/store"
)

func init() {
	register(func(mux *httpx.Mux, a *App) {
		mux.HandleFunc("POST "+apiPrefix+"/orgs/{org}/projects", a.handle(a.createProject))
		mux.HandleFunc("GET "+apiPrefix+"/projects", a.handle(a.listProjects))
		mux.HandleFunc("GET "+apiPrefix+"/projects/{org}/{proj}", a.handle(a.getProject))
		mux.HandleFunc("PATCH "+apiPrefix+"/projects/{org}/{proj}", a.handle(a.updateProject))
	})
}

func projectLocation(org, proj string) string { return apiPrefix + "/projects/" + org + "/" + proj }

func validVisibility(v string) bool {
	return v == store.VisibilityPrivate || v == store.VisibilityInternal || v == store.VisibilityPublic
}

// visibilityError validates a visibility value, including the rule that
// "public" needs PUBLIC_PROJECTS_ENABLED.
func (a *App) visibilityError(v string) *httpx.FieldError {
	if !validVisibility(v) {
		return &httpx.FieldError{Field: "visibility", Code: httpx.FieldInvalid, Message: "Must be private, internal or public."}
	}
	if v == store.VisibilityPublic && !a.Config.PublicProjectsEnabled {
		return &httpx.FieldError{Field: "visibility", Code: httpx.FieldInvalid, Message: "Public projects are disabled on this server."}
	}
	return nil
}

type projectCreate struct {
	Key        string  `json:"key"`
	Name       string  `json:"name"`
	Visibility *string `json:"visibility"`
	Scheme     *string `json:"scheme"`
}

func (a *App) createProject(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.OrgAccess(r, OrgCreateProject)
	if err != nil {
		return err
	}
	if err := requireActive(acc.Org); err != nil {
		return err
	}
	var in projectCreate
	if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
		return aerr
	}
	visibility, schemeName := store.VisibilityPrivate, scheme.XXYYName
	var fe httpx.FieldErrors
	fe.Add(keyError("key", in.Key))
	fe.Add(httpx.CheckName("name", in.Name, 1, 100))
	if in.Visibility != nil {
		visibility = *in.Visibility
		fe.Add(a.visibilityError(visibility))
	}
	if in.Scheme != nil {
		schemeName = *in.Scheme
	}
	sch, ok := a.Schemes.Get(schemeName)
	if !ok {
		fe.Add(&httpx.FieldError{Field: "scheme", Code: httpx.FieldInvalid,
			Message: "Unknown numbering scheme; supported: " + strings.Join(a.Schemes.Names(), ", ") + "."})
	}
	if aerr := fe.Err(); aerr != nil {
		return aerr
	}

	org, p := acc.Org, acc.Principal
	t := now()
	prefix := numbering.DefaultPrefix(orgPrefix(org), in.Key)
	proj := store.Project{
		ID: store.NewID(), OrgID: org.ID, Key: in.Key, Name: in.Name, Visibility: visibility,
		Prefix: prefix, PrefixLower: strings.ToLower(prefix), Scheme: sch.Name(),
		TreeVersion: 1, Version: 1, CreatedAt: t, UpdatedAt: t,
	}
	init, err := sch.Init()
	if err != nil {
		return err
	}
	proj.SchemeState = init.State
	top := store.Item{
		ID: store.NewID(), ProjectID: proj.ID, Type: store.ItemTypeAssembly, Code: init.TopCode,
		SchemeData: init.TopData, ParentID: nil, Name: in.Name, Status: store.StatusActive,
		CreatedBy: actorOf(p), Version: 1, CreatedAt: t, UpdatedAt: t,
	}
	err = a.Store.RunTx(r.Context(), func(ctx context.Context) error {
		n, err := a.Store.Projects().CountDocuments(ctx, bson.M{"orgId": org.ID, "key": in.Key})
		if err != nil {
			return err
		}
		if n > 0 {
			return errKeyTaken()
		}
		if err := a.prefixFree(ctx, proj.PrefixLower, ""); err != nil {
			return err
		}
		if _, err := a.Store.Projects().InsertOne(ctx, &proj); err != nil {
			return mapDup(err, map[string]*httpx.APIError{
				"orgId_key_unique": errKeyTaken(), "prefixLower_unique": errPrefixTaken()})
		}
		_, err = a.Store.Items().InsertOne(ctx, &top)
		return err
	})
	if err != nil {
		return err
	}
	v, err := a.projectView(r.Context(), p, org, &proj)
	if err != nil {
		return err
	}
	writeCreated(w, projectLocation(org.Key, proj.Key), proj.Version, v)
	return nil
}

// prefixFree returns 409 prefix_taken when prefixLower is the current prefix
// of a project other than exceptProject, or an alias of any project other than
// exceptProject. Run it inside the transaction that writes the prefix.
func (a *App) prefixFree(ctx context.Context, prefixLower, exceptProject string) error {
	cur := bson.M{"prefixLower": prefixLower}
	if exceptProject != "" {
		cur["_id"] = bson.M{"$ne": exceptProject}
	}
	n, err := a.Store.Projects().CountDocuments(ctx, cur)
	if err != nil {
		return err
	}
	if n > 0 {
		return errPrefixTaken()
	}
	al := bson.M{"prefixLower": prefixLower}
	if exceptProject != "" {
		al["projectId"] = bson.M{"$ne": exceptProject}
	}
	n, err = a.Store.PrefixAliases().CountDocuments(ctx, al)
	if err != nil {
		return err
	}
	if n > 0 {
		return errPrefixTaken()
	}
	return nil
}

func (a *App) listProjects(w http.ResponseWriter, r *http.Request) error {
	p, err := a.Principal(r, false)
	if err != nil {
		return err
	}
	page, aerr := httpx.ParsePage(r, maxPageLimit)
	if aerr != nil {
		return aerr
	}
	filter, err := a.Authorizer.ProjectFilter(r.Context(), p)
	if err != nil {
		return err
	}
	projects, next, err := pageByID(r.Context(), a.Store.Projects(), filter, page, func(x *store.Project) string { return x.ID })
	if err != nil {
		return err
	}
	views, err := a.projectViews(r.Context(), p, projects, nil)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, httpx.NewPaged(views, next))
	return nil
}

func (a *App) getProject(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.ProjectAccess(r, authz.NumberingView, true)
	if err != nil {
		return err
	}
	v, err := a.projectView(r.Context(), acc.Principal, acc.Org, acc.Project)
	if err != nil {
		return err
	}
	writeVersioned(w, http.StatusOK, acc.Project.Version, v)
	return nil
}

type projectUpdate struct {
	Name       *string `json:"name"`
	Visibility *string `json:"visibility"`
}

func (a *App) updateProject(w http.ResponseWriter, r *http.Request) error {
	acc, err := a.ProjectAccess(r, authz.CoreManageSettings, false)
	if err != nil {
		return err
	}
	proj := acc.Project
	if aerr := httpx.CheckIfMatch(r, proj.Version); aerr != nil {
		return aerr
	}
	var in projectUpdate
	if aerr := httpx.DecodeJSON(w, r, &in); aerr != nil {
		return aerr
	}
	var fe httpx.FieldErrors
	if in.Name != nil {
		fe.Add(httpx.CheckName("name", *in.Name, 1, 100))
	}
	if in.Visibility != nil {
		fe.Add(a.visibilityError(*in.Visibility))
	}
	if aerr := fe.Err(); aerr != nil {
		return aerr
	}
	set := bson.M{}
	var changes []audit.Change
	oldVisibility := proj.Visibility
	if in.Name != nil && *in.Name != proj.Name {
		set["name"] = *in.Name
	}
	if in.Visibility != nil && *in.Visibility != proj.Visibility {
		set["visibility"] = *in.Visibility
		changes = append(changes, audit.Change{Field: "visibility", From: oldVisibility, To: *in.Visibility})
	}
	if len(set) > 0 {
		t := now()
		set["updatedAt"] = t
		res, err := a.Store.Projects().UpdateOne(r.Context(), bson.M{"_id": proj.ID, "version": proj.Version},
			bson.M{"$set": set, "$inc": bson.M{"version": 1}})
		if err != nil {
			return err
		}
		if res.MatchedCount == 0 {
			return httpx.VersionConflict()
		}
		if n, ok := set["name"].(string); ok {
			proj.Name = n
		}
		if v, ok := set["visibility"].(string); ok {
			proj.Visibility = v
		}
		proj.UpdatedAt, proj.Version = t, proj.Version+1
		if len(changes) > 0 {
			a.Audit.Log(r.Context(), audit.Entry{
				Actor: acc.Principal.Sub, Action: "visibility_change", ObjectType: "project", ObjectID: proj.ID, Changes: changes,
			})
		}
	}
	v, err := a.projectView(r.Context(), acc.Principal, acc.Org, proj)
	if err != nil {
		return err
	}
	writeVersioned(w, http.StatusOK, proj.Version, v)
	return nil
}
