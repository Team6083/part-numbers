package store

import "time"

// MaterialRef is a material as shown on something that uses it.
type MaterialRef struct {
	ID   string `bson:"id" json:"id"`
	Name string `bson:"name" json:"name"`
}

// TotalsItem is the totals of one item.
type TotalsItem struct {
	ItemID      string       `bson:"itemId" json:"itemId"`
	Code        string       `bson:"code" json:"code"`
	PartNumber  string       `bson:"partNumber" json:"partNumber"`
	Name        string       `bson:"name" json:"name"`
	Type        string       `bson:"type" json:"type"`
	Total       int64        `bson:"total" json:"total"`
	Spares      int64        `bson:"spares" json:"spares"`
	Required    int64        `bson:"required" json:"required"`
	SpareSource string       `bson:"spareSource" json:"spareSource"`
	Material    *MaterialRef `bson:"material" json:"material"`
	Revision    *int         `bson:"revision" json:"revision"`
}

// TotalsPurchased is the totals of one partbook or custom part. Brand and
// Model are of custom parts, and of partbook parts without Part.
type TotalsPurchased struct {
	Kind        string  `bson:"kind" json:"kind"`
	ID          string  `bson:"id" json:"id"`
	Name        string  `bson:"name" json:"name"`
	Brand       *string `bson:"brand,omitempty" json:"brand,omitempty"`
	Model       *string `bson:"model,omitempty" json:"model,omitempty"`
	Total       int64   `bson:"total" json:"total"`
	Spares      int64   `bson:"spares" json:"spares"`
	Required    int64   `bson:"required" json:"required"`
	SpareSource string  `bson:"spareSource" json:"spareSource"`
	// Status and CategoryID are set for cached partbook parts only.
	Status     string `bson:"status,omitempty" json:"status,omitempty"`
	CategoryID string `bson:"categoryId,omitempty" json:"categoryId,omitempty"`
	// Part is not stored: a release has it once, in SnapshotPurchased.
	Part *PartbookDetails `bson:"-" json:"part,omitempty"`
}

// Totals is the totals of a draft at one version.
type Totals struct {
	Version   int64             `bson:"version" json:"version"`
	Items     []TotalsItem      `bson:"items" json:"items"`
	Purchased []TotalsPurchased `bson:"purchased" json:"purchased"`
}

// BOMRelease is a snapshot of a draft. After it is written only Label changes,
// which increases Version.
type BOMRelease struct {
	ID           string           `bson:"_id"`
	ProjectID    string           `bson:"projectId"`
	Major        int              `bson:"major"` // from 1
	Minor        int              `bson:"minor"` // from 0
	Label        string           `bson:"label"`
	Note         string           `bson:"note"`
	DraftVersion int64            `bson:"draftVersion"`
	Snapshot     ReleaseSnapshot  `bson:"snapshot"`
	Warnings     []ReleaseWarning `bson:"warnings"`
	ReleasedBy   Actor            `bson:"releasedBy"`
	ReleasedAt   time.Time        `bson:"releasedAt"`
	Version      int64            `bson:"version"`
	CreatedAt    time.Time        `bson:"createdAt"`
	UpdatedAt    time.Time        `bson:"updatedAt"`
}

// ReleaseWarning is something a release was made in spite of.
type ReleaseWarning struct {
	Code string   `bson:"code" json:"code"`
	IDs  []string `bson:"ids" json:"ids"`
}

// ReleaseSnapshot holds copies of everything a release was made of.
type ReleaseSnapshot struct {
	Lines      []SnapshotLine      `bson:"lines" json:"lines"`
	Overrides  []SnapshotOverride  `bson:"overrides" json:"overrides"`
	SpareRules []SnapshotSpareRule `bson:"spareRules" json:"spareRules"`
	// Items are the items the lines and overrides refer to and the top-level
	// assemblies.
	Items []SnapshotItem `bson:"items" json:"items"`
	// Purchased are the partbook and custom parts the lines and overrides
	// refer to.
	Purchased []SnapshotPurchased `bson:"purchased" json:"purchased"`
	Totals    Totals              `bson:"totals" json:"totals"`
}

// SnapshotLine is a BOM line as released.
type SnapshotLine struct {
	ID           string `bson:"id" json:"id"`
	ParentItemID string `bson:"parentItemId" json:"parentItemId"`
	ChildKind    string `bson:"childKind" json:"childKind"`
	ChildID      string `bson:"childId" json:"childId"`
	Quantity     int    `bson:"quantity" json:"quantity"`
	Note         string `bson:"note" json:"note"`
}

// SnapshotOverride is an override as released, with the name of its material.
type SnapshotOverride struct {
	TargetKind string       `bson:"targetKind" json:"targetKind"`
	TargetID   string       `bson:"targetId" json:"targetId"`
	Material   *MaterialRef `bson:"material" json:"material"`
	Spares     *int         `bson:"spares" json:"spares"`
}

// SnapshotSpareRule is a spare rule as released. TargetName is the material
// name of a material rule and empty for a category rule.
type SnapshotSpareRule struct {
	ID         string `bson:"id" json:"id"`
	TargetKind string `bson:"targetKind" json:"targetKind"`
	TargetID   string `bson:"targetId" json:"targetId"`
	TargetName string `bson:"targetName,omitempty" json:"targetName,omitempty"`
	RatioPct   int    `bson:"ratioPct" json:"-"`
	Add        int    `bson:"add" json:"add"`
	Min        int    `bson:"min" json:"min"`
}

// SnapshotItem is an item as released. Material is the item's own material.
type SnapshotItem struct {
	ItemID     string       `bson:"itemId" json:"itemId"`
	Code       string       `bson:"code" json:"code"`
	PartNumber string       `bson:"partNumber" json:"partNumber"`
	Name       string       `bson:"name" json:"name"`
	Type       string       `bson:"type" json:"type"`
	Material   *MaterialRef `bson:"material" json:"material"`
	Revision   *int         `bson:"revision" json:"revision"`
}

// SnapshotPurchased is a partbook or custom part as released. URL and Note
// are of custom parts; Status, CategoryID, CategoryPath and FetchedAt of
// partbook parts. Part is missing in releases made before it existed; Brand
// and Model are of custom parts, and of partbook parts without Part.
type SnapshotPurchased struct {
	Kind         string           `bson:"kind" json:"kind"`
	ID           string           `bson:"id" json:"id"`
	Name         string           `bson:"name" json:"name"`
	Part         *PartbookDetails `bson:"part,omitempty" json:"part,omitempty"`
	Brand        *string          `bson:"brand,omitempty" json:"brand,omitempty"`
	Model        *string          `bson:"model,omitempty" json:"model,omitempty"`
	URL          string           `bson:"url,omitempty" json:"url,omitempty"`
	Note         string           `bson:"note,omitempty" json:"note,omitempty"`
	Status       string           `bson:"status,omitempty" json:"status,omitempty"`
	CategoryID   string           `bson:"categoryId,omitempty" json:"categoryId,omitempty"`
	CategoryPath []string         `bson:"categoryPath,omitempty" json:"categoryPath,omitempty"`
	FetchedAt    *time.Time       `bson:"fetchedAt,omitempty" json:"fetchedAt,omitempty"`
}

// BOMShareLink lets anyone holding Token read one release without signing in.
// A release has at most one. The token is kept as is so that it can be shown
// again to those who manage the link; it only guards data in the same
// database. It must never be logged.
type BOMShareLink struct {
	ID string `bson:"_id"`
	// TokenHash finds the link of a token. Queries can end up in the logs of
	// MongoDB, so the token itself is never part of one.
	TokenHash []byte `bson:"tokenHash"`
	// TokenSealed is the encrypted token, for showing the link again.
	TokenSealed []byte    `bson:"tokenSealed"`
	ProjectID   string    `bson:"projectId"`
	ReleaseID   string    `bson:"releaseId"`
	CreatedBy   Actor     `bson:"createdBy"`
	CreatedAt   time.Time `bson:"createdAt"`
}
