// Package scheme defines the numbering scheme interface (spec 4.2), a
// registry of implementations, and the xxyy scheme (spec 4.3).
//
// Schemes are pure: they map values to values and never touch the database.
// The caller runs them inside a Mongo transaction and writes the results back.
// Common code must treat schemeState, schemeData and code as opaque and only
// go through this interface.
package scheme

import (
	"errors"
	"fmt"
	"regexp"
)

// ItemType is the item type shared by all schemes.
type ItemType string

const (
	Assembly ItemType = "assembly"
	Part     ItemType = "part"
)

// Valid reports whether t is a known item type.
func (t ItemType) Valid() bool { return t == Assembly || t == Part }

// Data is scheme-owned state or per-item data. It is assignable from and to
// bson.M, so callers can pass store model fields directly. Schemes never
// mutate the maps they receive; they return fresh copies.
type Data = map[string]any

// ErrExhausted is returned by Allocate when the scheme has run out of
// numbers. The project state is unchanged.
var ErrExhausted = errors.New("scheme: numbers exhausted")

// Item is the view of an existing item that a scheme may inspect.
type Item struct {
	Type ItemType
	Code string
	Data Data
}

// InitResult is what a scheme produces when a project is created.
type InitResult struct {
	State   Data   // initial project schemeState
	TopCode string // code of the top assembly
	TopData Data   // schemeData of the top assembly
}

// AllocateInput is the input of Allocate.
type AllocateInput struct {
	State  Data     // project schemeState
	Parent Item     // parent assembly (must be an assembly)
	Type   ItemType // type of the new item
}

// AllocateResult is the output of Allocate. The caller writes State to the
// project and ParentData to the parent item, and stores Code/Data on the new
// item, all in one transaction.
type AllocateResult struct {
	Code       string
	Data       Data
	State      Data
	ParentData Data
}

// ParseResult is the output of a successful Parse.
type ParseResult struct {
	// Type is the item type encoded in the string; valid only if TypeKnown.
	Type      ItemType
	TypeKnown bool
	// Code is the normalized code to look up.
	Code string
}

// Scheme is a numbering scheme. Every capability of spec 4.2 is covered.
type Scheme interface {
	// Name is the registered name, stored in project.scheme.
	Name() string
	// Init produces the initial project state and the top assembly.
	Init() (InitResult, error)
	// Allocate assigns the next number. It returns ErrExhausted when
	// numbers have run out; the inputs are never modified.
	Allocate(AllocateInput) (AllocateResult, error)
	// Parse interprets a string (the part number without its prefix).
	// ok is false when the format does not match.
	Parse(s string) (res ParseResult, ok bool)
	// CanReparent reports whether the item may change parent. It runs
	// before the common checks.
	CanReparent(Item) bool
	// PublicData returns the schemeData to expose in API output (without
	// internal counters).
	PublicData(Data) Data
}

var (
	codeRe = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,38}[A-Za-z0-9])?$`)
	nameRe = regexp.MustCompile(`^[a-z0-9-]{1,32}$`)
)

// ValidateCode checks the rules for an item code (spec 4.2): alphanumeric and
// "-", 1-40 characters, no leading or trailing "-".
func ValidateCode(code string) error {
	if !codeRe.MatchString(code) {
		return fmt.Errorf("scheme: invalid code %q", code)
	}
	return nil
}

// ValidateName checks the rules for a scheme name: lowercase alphanumeric and
// "-", 1-32 characters.
func ValidateName(name string) error {
	if !nameRe.MatchString(name) {
		return fmt.Errorf("scheme: invalid scheme name %q", name)
	}
	return nil
}

func cloneData(d Data) Data {
	out := make(Data, len(d))
	for k, v := range d {
		out[k] = v
	}
	return out
}
