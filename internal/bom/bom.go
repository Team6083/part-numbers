// Package bom holds the pure rules of the bill of materials: the subtree
// restriction on item lines and the problems a draft can have. It does not
// touch the database; handlers load the lines and items and pass them in.
package bom

import "github.com/team6083/part-numbers/internal/store"

// Draft problem codes. A draft with problems is still editable, but cannot be
// released.
const (
	ProblemEmptyBOM          = "empty_bom"
	ProblemObsoleteReference = "obsolete_reference"
	ProblemOutsideSubtree    = "outside_subtree"
	ProblemMissingRevision   = "missing_revision"
)

// Problem is one kind of problem of a draft together with everything it
// affects. Add a new code by returning another Problem from DraftProblems;
// clients that do not know a code can still show it.
type Problem struct {
	Code string `json:"code"`
	// LineIDs are the lines the problem is about, in line order.
	LineIDs []string `json:"lineIds"`
	// ItemIDs are the items the problem is about (the obsolete items, the
	// children that left the subtree), without duplicates.
	ItemIDs []string `json:"itemIds"`
}

// Items indexes the items of one project by id.
type Items map[string]*store.Item

// NewItems indexes items.
func NewItems(items []store.Item) Items {
	m := make(Items, len(items))
	for i := range items {
		m[items[i].ID] = &items[i]
	}
	return m
}

// ParentOf is the parent lookup IsStrictDescendant needs: the parent id of an
// item (nil for the top assembly) and whether the item exists.
type ParentOf func(id string) (parent *string, ok bool)

// ParentOf returns the lookup over these items.
func (it Items) ParentOf() ParentOf {
	return func(id string) (*string, bool) {
		x, ok := it[id]
		if !ok {
			return nil, false
		}
		return x.ParentID, true
	}
}

// IsStrictDescendant reports whether node lies anywhere below ancestor in the
// item tree. An item is not its own descendant. A loop in the data ends the
// walk with false.
func IsStrictDescendant(node, ancestor string, parentOf ParentOf) bool {
	seen := map[string]bool{}
	cur := node
	for !seen[cur] {
		seen[cur] = true
		p, ok := parentOf(cur)
		if !ok || p == nil {
			return false
		}
		if *p == ancestor {
			return true
		}
		cur = *p
	}
	return false
}

// LineProblems lists the problem codes of one line: obsolete_reference when
// its parent item, or its item child, is obsolete; outside_subtree when its
// item child is no longer below its parent.
func LineProblems(l *store.BOMLine, items Items) []string {
	codes := []string{}
	parent := items[l.ParentItemID]
	var child *store.Item
	if l.ChildKind == store.ChildItem {
		child = items[l.ChildID]
	}
	if (parent != nil && parent.Status == store.StatusObsolete) ||
		(child != nil && child.Status == store.StatusObsolete) {
		codes = append(codes, ProblemObsoleteReference)
	}
	if l.ChildKind == store.ChildItem && !IsStrictDescendant(l.ChildID, l.ParentItemID, items.ParentOf()) {
		codes = append(codes, ProblemOutsideSubtree)
	}
	return codes
}

// DraftProblems lists the problems of a draft made of lines, one entry per
// code, in a fixed order; a code without affected lines is not listed.
// A draft without lines has empty_bom. missing_revision is about the parts
// with a total above 0 and no revision.
func DraftProblems(lines []store.BOMLine, items Items) []Problem {
	out := []Problem{}
	if len(lines) == 0 {
		return append(out, Problem{Code: ProblemEmptyBOM, LineIDs: []string{}, ItemIDs: []string{}})
	}
	list := make([]store.Item, 0, len(items))
	for _, it := range items {
		list = append(list, *it)
	}
	totals := Calculate(Input{Items: list, Lines: lines}).Items
	revision := newProblem(ProblemMissingRevision)
	obsolete := newProblem(ProblemObsoleteReference)
	outside := newProblem(ProblemOutsideSubtree)
	for i := range lines {
		l := &lines[i]
		if ch := items[l.ChildID]; l.ChildKind == store.ChildItem && ch != nil && ch.Type == store.ItemTypePart &&
			ch.Revision == nil && totals[ch.ID].Total > 0 {
			revision.addLine(l.ID)
			revision.addItem(ch.ID)
		}
		for _, c := range LineProblems(l, items) {
			switch c {
			case ProblemObsoleteReference:
				obsolete.addLine(l.ID)
				if p := items[l.ParentItemID]; p != nil && p.Status == store.StatusObsolete {
					obsolete.addItem(p.ID)
				}
				if ch := items[l.ChildID]; l.ChildKind == store.ChildItem && ch != nil && ch.Status == store.StatusObsolete {
					obsolete.addItem(ch.ID)
				}
			case ProblemOutsideSubtree:
				outside.addLine(l.ID)
				outside.addItem(l.ChildID)
			}
		}
	}
	for _, p := range []*problemBuilder{revision, obsolete, outside} {
		if len(p.LineIDs) > 0 {
			out = append(out, p.Problem)
		}
	}
	return out
}

type problemBuilder struct {
	Problem
	items map[string]bool
}

func newProblem(code string) *problemBuilder {
	return &problemBuilder{Problem: Problem{Code: code, LineIDs: []string{}, ItemIDs: []string{}}, items: map[string]bool{}}
}

func (p *problemBuilder) addLine(id string) { p.LineIDs = append(p.LineIDs, id) }

func (p *problemBuilder) addItem(id string) {
	if !p.items[id] {
		p.items[id] = true
		p.ItemIDs = append(p.ItemIDs, id)
	}
}

// BrokenByMove returns the item lines that are legal now but would not be
// after item movedID is given the parent newParentID: the child of the line
// would no longer be a strict descendant of the line's parent. parentOf
// describes the tree before the move.
func BrokenByMove(lines []store.BOMLine, parentOf ParentOf, movedID, newParentID string) []store.BOMLine {
	after := func(id string) (*string, bool) {
		if id == movedID {
			return &newParentID, true
		}
		return parentOf(id)
	}
	var broken []store.BOMLine
	for _, l := range lines {
		if l.ChildKind != store.ChildItem {
			continue
		}
		if IsStrictDescendant(l.ChildID, l.ParentItemID, parentOf) && !IsStrictDescendant(l.ChildID, l.ParentItemID, after) {
			broken = append(broken, l)
		}
	}
	return broken
}
