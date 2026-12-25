package api

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/part-numbers/internal/auth"
	"github.com/team6083/part-numbers/internal/numbering"
	"github.com/team6083/part-numbers/internal/scheme"
	"github.com/team6083/part-numbers/internal/store"
)

type itemView struct {
	ID          string         `json:"id"`
	ProjectKey  string         `json:"projectKey"`
	Scheme      string         `json:"scheme"`
	Type        string         `json:"type"`
	Code        string         `json:"code"`
	PartNumber  string         `json:"partNumber"`
	SchemeData  map[string]any `json:"schemeData"`
	ParentID    *string        `json:"parentId"`
	SourceID    *string        `json:"sourceId"`
	Material    *materialRef   `json:"material"`
	Revision    *int           `json:"revision"`
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Status      string         `json:"status"`
	FolderPath  string         `json:"folderPath"`
	CreatedBy   *actorView     `json:"createdBy,omitempty"`
	CreatedAt   time.Time      `json:"createdAt"`
	UpdatedAt   time.Time      `json:"updatedAt"`
	Version     int64          `json:"version"`
}

// materialRef is the material of an item as shown on the item.
type materialRef = store.MaterialRef

type itemLookupView struct {
	itemView
	MatchedAlias bool `json:"matchedAlias"`
}

// itemBuilder turns items of one project into views. It is the only place
// that touches scheme data for output, and always through the scheme.
type itemBuilder struct {
	sch       scheme.Scheme
	projKey   string // "<org>/<proj>"
	prefix    string
	schName   string
	principal *auth.Principal
	// users are the creators of the items; see App.itemCreators.
	users knownUsers
	// materials maps material ids to names; see App.itemMaterialNames.
	materials map[string]string
}

func (a *App) newItemBuilder(p *auth.Principal, org *store.Org, proj *store.Project) (*itemBuilder, error) {
	sch, ok := a.Schemes.Get(proj.Scheme)
	if !ok {
		return nil, fmt.Errorf("project %s uses unregistered scheme %q", proj.ID, proj.Scheme)
	}
	return &itemBuilder{sch: sch, projKey: org.Key + "/" + proj.Key, prefix: proj.Prefix,
		schName: proj.Scheme, principal: p}, nil
}

func (b *itemBuilder) view(it *store.Item, folder string) itemView {
	data := b.sch.PublicData(it.SchemeData)
	if data == nil {
		data = map[string]any{}
	}
	v := itemView{
		ID: it.ID, ProjectKey: b.projKey, Scheme: b.schName, Type: it.Type, Code: it.Code,
		PartNumber: numbering.FullNumber(b.prefix, it.Code), SchemeData: data, ParentID: it.ParentID,
		SourceID: it.SourceID, Revision: it.Revision,
		Name: it.Name, Description: it.Description, Status: it.Status, FolderPath: folder,
		CreatedAt: it.CreatedAt.UTC(), UpdatedAt: it.UpdatedAt.UTC(), Version: it.Version,
	}
	if it.MaterialID != nil {
		if name, ok := b.materials[*it.MaterialID]; ok {
			v.Material = &materialRef{ID: *it.MaterialID, Name: name}
		}
	}
	v.CreatedBy = b.users.actorFor(b.principal, it.CreatedBy)
	return v
}

// itemCreators reads the creators of items with a single query.
func (a *App) itemCreators(ctx context.Context, p *auth.Principal, items ...store.Item) knownUsers {
	actors := make([]store.Actor, len(items))
	for i := range items {
		actors[i] = items[i].CreatedBy
	}
	return a.actorUsers(ctx, p, actors...)
}

func node(it *store.Item) numbering.Node {
	return numbering.Node{ID: it.ID, ParentID: it.ParentID, Type: scheme.ItemType(it.Type), Code: it.Code}
}

// folderPath computes the folder path of one item by walking up its
// ancestors (one query per level, ancestors are few).
func (a *App) folderPath(ctx context.Context, proj *store.Project, it *store.Item) (string, error) {
	cache := map[string]numbering.Node{it.ID: node(it)}
	var qerr error
	get := func(id string) (numbering.Node, bool) {
		if n, ok := cache[id]; ok {
			return n, true
		}
		var x store.Item
		err := a.Store.Items().FindOne(ctx, bson.M{"_id": id, "projectId": proj.ID},
			options.FindOne().SetProjection(bson.M{"parentId": 1, "type": 1, "code": 1})).Decode(&x)
		if err != nil {
			if !isNoDocs(err) {
				qerr = err
			}
			return numbering.Node{}, false
		}
		cache[id] = node(&x)
		return cache[id], true
	}
	path, err := numbering.FolderPath(node(it), proj.Prefix, get)
	if qerr != nil {
		return "", qerr
	}
	return path, err
}

// singleView builds the view of one item.
func (a *App) singleView(ctx context.Context, p *auth.Principal, org *store.Org, proj *store.Project, it *store.Item) (itemView, error) {
	b, err := a.newItemBuilder(p, org, proj)
	if err != nil {
		return itemView{}, err
	}
	if b.materials, err = a.itemMaterialNames(ctx, *it); err != nil {
		return itemView{}, err
	}
	b.users = a.itemCreators(ctx, p, *it)
	folder, err := a.folderPath(ctx, proj, it)
	if err != nil {
		return itemView{}, err
	}
	return b.view(it, folder), nil
}

// writeItem sends an item with its ETag.
func (a *App) writeItem(w http.ResponseWriter, ctx context.Context, status int, p *auth.Principal, org *store.Org, proj *store.Project, it *store.Item) error {
	v, err := a.singleView(ctx, p, org, proj, it)
	if err != nil {
		return err
	}
	writeVersioned(w, status, it.Version, v)
	return nil
}
