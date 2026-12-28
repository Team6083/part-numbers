package store

import (
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// Actor identifies who did something: the token's sub and display name.
type Actor struct {
	ID   string `bson:"id" json:"id"`
	Name string `bson:"name" json:"name"`
}

// Visibility values of a project.
const (
	VisibilityPrivate  = "private"
	VisibilityInternal = "internal"
	VisibilityPublic   = "public"
)

// Item types and statuses.
const (
	ItemTypeAssembly  = "assembly"
	ItemTypePart      = "part"
	ItemTypeMultibody = "multibody"

	StatusActive   = "active"
	StatusObsolete = "obsolete"
)

// Binding scope types, subject types and roles.
const (
	ScopeOrg     = "org"
	ScopeProject = "project"

	SubjectGroup      = "group"
	SubjectRealmRole  = "realm_role"
	SubjectClientRole = "client_role"
	SubjectUser       = "user"

	// The keys of the built-in roles; authz defines what each one grants.
	RoleViewer   = "viewer"
	RoleEditor   = "editor"
	RoleReviewer = "reviewer"
	RoleAdmin    = "admin"
)

// Org statuses.
const (
	OrgActive   = "active"
	OrgArchived = "archived"
)

// Org is a team. Version starts at 1 and increases by one on every write.
type Org struct {
	ID   string `bson:"_id" json:"id"`
	Key  string `bson:"key" json:"key"`
	Name string `bson:"name" json:"name"`
	// Prefix starts the default prefix of new projects. Orgs stored before
	// the field existed have none; read it through the numbering default.
	Prefix string `bson:"prefix,omitempty" json:"prefix"`
	// ArchivedAt is set while the org is archived (read-only).
	ArchivedAt *time.Time `bson:"archivedAt,omitempty" json:"archivedAt"`
	Version    int64      `bson:"version" json:"version"`
	CreatedAt  time.Time  `bson:"createdAt" json:"createdAt"`
	UpdatedAt  time.Time  `bson:"updatedAt" json:"updatedAt"`
}

// Archived reports whether the org is archived.
func (o *Org) Archived() bool { return o.ArchivedAt != nil }

// Status is OrgActive or OrgArchived.
func (o *Org) Status() string {
	if o.Archived() {
		return OrgArchived
	}
	return OrgActive
}

// Project belongs to an org.
type Project struct {
	ID          string `bson:"_id" json:"id"`
	OrgID       string `bson:"orgId" json:"orgId"`
	Key         string `bson:"key" json:"key"`
	Name        string `bson:"name" json:"name"`
	Visibility  string `bson:"visibility" json:"visibility"`
	Prefix      string `bson:"prefix" json:"prefix"`
	PrefixLower string `bson:"prefixLower" json:"-"`
	Scheme      string `bson:"scheme" json:"scheme"`
	// SchemeState belongs to the numbering scheme; only scheme code reads or
	// writes it.
	SchemeState bson.M `bson:"schemeState" json:"-"`
	// TreeVersion increases on every tree change, when an item line is added
	// to the BOM and when a part gets a new source (the last two so that they
	// conflict with concurrent tree changes).
	TreeVersion int64 `bson:"treeVersion" json:"-"`
	// Version is the ETag version of the project settings document.
	Version   int64     `bson:"version" json:"version"`
	CreatedAt time.Time `bson:"createdAt" json:"createdAt"`
	UpdatedAt time.Time `bson:"updatedAt" json:"updatedAt"`
}

// PrefixAlias is a retired prefix kept forever for its project.
type PrefixAlias struct {
	Prefix      string    `bson:"prefix"`
	PrefixLower string    `bson:"prefixLower"`
	ProjectID   string    `bson:"projectId"`
	RetiredAt   time.Time `bson:"retiredAt"`
}

// Item is an allocated part number.
type Item struct {
	ID        string `bson:"_id" json:"id"`
	ProjectID string `bson:"projectId" json:"projectId"`
	Type      string `bson:"type" json:"type"`
	Code      string `bson:"code" json:"code"`
	// SchemeData belongs to the numbering scheme; only scheme code reads or
	// writes it.
	SchemeData  bson.M    `bson:"schemeData" json:"-"`
	ParentID    *string   `bson:"parentId" json:"parentId"`
	SourceID    *string   `bson:"sourceId" json:"sourceId"`
	MaterialID  *string   `bson:"materialId" json:"materialId"`
	Revision    *int      `bson:"revision" json:"revision"`
	Name        string    `bson:"name" json:"name"`
	Description string    `bson:"description" json:"description"`
	Status      string    `bson:"status" json:"status"`
	CreatedBy   Actor     `bson:"createdBy" json:"createdBy"`
	Version     int64     `bson:"version" json:"version"`
	CreatedAt   time.Time `bson:"createdAt" json:"createdAt"`
	UpdatedAt   time.Time `bson:"updatedAt" json:"updatedAt"`
}

// Material statuses.
const (
	MaterialActive  = "active"
	MaterialRetired = "retired"
)

// Material is a machining material option, one list for the whole site.
// NameLower is the unique key; Name keeps the case it was entered with.
type Material struct {
	ID        string    `bson:"_id" json:"id"`
	Name      string    `bson:"name" json:"name"`
	NameLower string    `bson:"nameLower" json:"-"`
	Status    string    `bson:"status" json:"status"`
	SortOrder int       `bson:"sortOrder" json:"sortOrder"`
	Version   int64     `bson:"version" json:"version"`
	CreatedAt time.Time `bson:"createdAt" json:"createdAt"`
	UpdatedAt time.Time `bson:"updatedAt" json:"updatedAt"`
}

// Binding grants a subject a role on an org or project.
type Binding struct {
	ID          string    `bson:"_id" json:"id"`
	ScopeType   string    `bson:"scopeType" json:"scopeType"`
	ScopeID     string    `bson:"scopeId" json:"scopeId"`
	SubjectType string    `bson:"subjectType" json:"subjectType"`
	Subject     string    `bson:"subject" json:"subject"`
	Roles       []string  `bson:"roles" json:"roles"`
	CreatedBy   Actor     `bson:"createdBy" json:"createdBy"`
	Version     int64     `bson:"version" json:"version"`
	CreatedAt   time.Time `bson:"createdAt" json:"createdAt"`
}

// User is a profile cached from tokens so admins can search and bind people.
// The _id is the token's sub.
type User struct {
	ID    string `bson:"_id" json:"id"`
	Email string `bson:"email" json:"email"`
	Name  string `bson:"name" json:"name"`
	// Profile is null when the token had no name claims.
	Profile NameProfile `bson:"profile" json:"profile,omitempty"`
	// SearchNames are the lowercase strings a user search matches; they are
	// derived from the other fields and never returned.
	SearchNames []string  `bson:"searchNames" json:"-"`
	FirstSeenAt time.Time `bson:"firstSeenAt" json:"firstSeenAt"`
}

// NameProfile holds the name claims of a token under their claim names, for
// clients that build a display name from them.
type NameProfile map[string]string

// BOM line child kinds.
const (
	ChildItem     = "item"
	ChildPartbook = "partbook"
	ChildCustom   = "custom"
)

// BOMDraft is the one editable bill of materials of a project, created by the
// first write to it. Version increases on every write to anything in the
// draft (lines, custom parts), in the same transaction as the write.
type BOMDraft struct {
	ID        string `bson:"_id" json:"id"`
	ProjectID string `bson:"projectId" json:"projectId"`
	Version   int64  `bson:"version" json:"version"`
	// LastMajor and LastMinor number the newest release; both are 0 before the
	// first one.
	LastMajor int       `bson:"lastMajor" json:"lastMajor"`
	LastMinor int       `bson:"lastMinor" json:"lastMinor"`
	CreatedAt time.Time `bson:"createdAt" json:"createdAt"`
	UpdatedAt time.Time `bson:"updatedAt" json:"updatedAt"`
}

// BOMLine says that assembly ParentItemID uses Quantity of the child. ChildID
// is an item id, a partbook part id or a custom part id, by ChildKind.
type BOMLine struct {
	ID           string    `bson:"_id" json:"id"`
	ProjectID    string    `bson:"projectId" json:"projectId"`
	ParentItemID string    `bson:"parentItemId" json:"parentItemId"`
	ChildKind    string    `bson:"childKind" json:"childKind"`
	ChildID      string    `bson:"childId" json:"childId"`
	Quantity     int       `bson:"quantity" json:"quantity"`
	Note         string    `bson:"note" json:"note"`
	Version      int64     `bson:"version" json:"version"`
	CreatedAt    time.Time `bson:"createdAt" json:"createdAt"`
	UpdatedAt    time.Time `bson:"updatedAt" json:"updatedAt"`
}

// CustomPart is a purchased part of one project that is not (yet) in
// partbook. Once LinkedPartbookID is set it is read-only.
type CustomPart struct {
	ID               string    `bson:"_id" json:"id"`
	ProjectID        string    `bson:"projectId" json:"projectId"`
	Name             string    `bson:"name" json:"name"`
	Brand            string    `bson:"brand" json:"brand"`
	Model            string    `bson:"model" json:"model"`
	URL              string    `bson:"url" json:"url"`
	Note             string    `bson:"note" json:"note"`
	LinkedPartbookID *string   `bson:"linkedPartbookId" json:"linkedPartbookId"`
	CreatedBy        Actor     `bson:"createdBy" json:"createdBy"`
	Version          int64     `bson:"version" json:"version"`
	CreatedAt        time.Time `bson:"createdAt" json:"createdAt"`
	UpdatedAt        time.Time `bson:"updatedAt" json:"updatedAt"`
}

// Spare rule target kinds.
const (
	RuleMaterial         = "material"
	RulePartbookCategory = "partbookCategory"
)

// BOMOverride changes the material or the spares of one thing a BOM uses. It
// hangs on the used thing (TargetKind is a BOM line child kind), not on a
// line. A document with both fields nil does not exist.
type BOMOverride struct {
	ID         string    `bson:"_id" json:"id"`
	ProjectID  string    `bson:"projectId" json:"projectId"`
	TargetKind string    `bson:"targetKind" json:"targetKind"`
	TargetID   string    `bson:"targetId" json:"targetId"`
	MaterialID *string   `bson:"materialId" json:"materialId"`
	Spares     *int      `bson:"spares" json:"spares"`
	Version    int64     `bson:"version" json:"version"`
	CreatedAt  time.Time `bson:"createdAt" json:"createdAt"`
	UpdatedAt  time.Time `bson:"updatedAt" json:"updatedAt"`
}

// SpareRule says how many spares of everything with a material, or in a
// partbook category, a project keeps. RatioPct is the ratio in hundredths
// (50 is 0.5), so that no floating point number is stored.
type SpareRule struct {
	ID         string    `bson:"_id" json:"id"`
	ProjectID  string    `bson:"projectId" json:"projectId"`
	TargetKind string    `bson:"targetKind" json:"targetKind"`
	TargetID   string    `bson:"targetId" json:"targetId"`
	RatioPct   int       `bson:"ratioPct" json:"ratioPct"`
	Add        int       `bson:"add" json:"add"`
	Min        int       `bson:"min" json:"min"`
	Version    int64     `bson:"version" json:"version"`
	CreatedAt  time.Time `bson:"createdAt" json:"createdAt"`
	UpdatedAt  time.Time `bson:"updatedAt" json:"updatedAt"`
}

// Partbook cache statuses: partbook's own two, and PartbookMissing for a part
// partbook no longer has.
const (
	PartbookActive   = "active"
	PartbookInactive = "inactive"
	PartbookMissing  = "missing"
)

// PartbookDetails is everything shown about a partbook part. The lists are
// never nil.
type PartbookDetails struct {
	Name        string `bson:"name" json:"name"`
	Description string `bson:"description" json:"description"`
	// Category is the category names from the top-level one down.
	Category []string `bson:"category" json:"category"`
	Unit     *string  `bson:"unit" json:"unit"` // nil counts in pieces
	Status   string   `bson:"status" json:"status"`
	// Parameters are the effective values, inherited ones included.
	Parameters []PartbookParameter `bson:"parameters" json:"parameters"`
	// ManufacturerParts and SupplierParts are the active ones, in partbook's
	// order.
	ManufacturerParts []PartbookManufacturerPart `bson:"manufacturerParts" json:"manufacturerParts"`
	SupplierParts     []PartbookSupplierPart     `bson:"supplierParts" json:"supplierParts"`
	FetchedAt         time.Time                  `bson:"fetchedAt" json:"fetchedAt"`
}

// PartbookParameter is one parameter value of a partbook part.
type PartbookParameter struct {
	Name  string  `bson:"name" json:"name"`
	Value string  `bson:"value" json:"value"`
	Unit  *string `bson:"unit" json:"unit"`
}

// PartbookManufacturerPart is a product a partbook part can be. Company is
// empty when the company no longer exists.
type PartbookManufacturerPart struct {
	ID          string  `bson:"id" json:"id"`
	Company     string  `bson:"company" json:"company"`
	MPN         string  `bson:"mpn" json:"mpn"`
	URL         *string `bson:"url" json:"url"`
	Description string  `bson:"description" json:"description"`
}

// PartbookSupplierPart is an offer of a supplier for a partbook part. Company
// is empty when the company no longer exists.
type PartbookSupplierPart struct {
	ID           string  `bson:"id" json:"id"`
	Company      string  `bson:"company" json:"company"`
	SKU          *string `bson:"sku" json:"sku"`
	URL          *string `bson:"url" json:"url"`
	PackQuantity string  `bson:"packQuantity" json:"packQuantity"`
	PackUnit     *string `bson:"packUnit" json:"packUnit"` // nil follows the unit of the part
	// ManufacturerPartID may be of an inactive manufacturer part, which is
	// not in ManufacturerParts.
	ManufacturerPartID *string `bson:"manufacturerPartId" json:"manufacturerPartId"`
	Description        string  `bson:"description" json:"description"`
}

// PartbookPart is the cached data of one partbook part, shared by all
// projects. It is written only when partbook is read, so it can be shown while
// partbook is down.
type PartbookPart struct {
	ID         string `bson:"_id" json:"id"`
	PartbookID string `bson:"partbookId" json:"partbookId"`
	Name       string `bson:"name" json:"name"`
	// Details is nil in a row written before details were read. Such a row
	// has Brand and Model instead, which are removed when Details is written:
	// a row with both was last written by an older version, so its Details
	// are outdated. Use CurrentDetails.
	Details    *PartbookDetails `bson:"part,omitempty" json:"part,omitempty"`
	Brand      *string          `bson:"brand,omitempty" json:"brand,omitempty"`
	Model      *string          `bson:"model,omitempty" json:"model,omitempty"`
	CategoryID string           `bson:"categoryId" json:"categoryId"`
	// CategoryPath is the category ids from the top-level one down to
	// CategoryID; spare rules are looked up along it.
	CategoryPath []string  `bson:"categoryPath" json:"categoryPath"`
	Status       string    `bson:"status" json:"status"`
	FetchedAt    time.Time `bson:"fetchedAt" json:"fetchedAt"`
	Version      int64     `bson:"version" json:"version"`
	CreatedAt    time.Time `bson:"createdAt" json:"createdAt"`
	UpdatedAt    time.Time `bson:"updatedAt" json:"updatedAt"`
}

// CurrentDetails is a copy of Details with the current status: a part marked
// missing keeps its details and the time they were read. It is nil when Brand
// and Model are to be shown instead.
func (p *PartbookPart) CurrentDetails() *PartbookDetails {
	if p.Details == nil || p.Brand != nil {
		return nil
	}
	d := *p.Details
	d.Status, d.FetchedAt = p.Status, d.FetchedAt.UTC()
	return &d
}
