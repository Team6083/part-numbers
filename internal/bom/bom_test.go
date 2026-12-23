package bom_test

import (
	"slices"
	"testing"

	"github.com/team6083/part-numbers/internal/bom"
	"github.com/team6083/part-numbers/internal/store"
)

func ptr(s string) *string { return &s }

// tree: 0000 > {0200 > {0400 > {0401}}, 0300}; 0200 and 0300 are assemblies.
func tree() bom.Items {
	return bom.NewItems([]store.Item{
		{ID: "0000", Type: store.ItemTypeAssembly, Status: store.StatusActive},
		{ID: "0200", ParentID: ptr("0000"), Type: store.ItemTypeAssembly, Status: store.StatusActive},
		{ID: "0300", ParentID: ptr("0000"), Type: store.ItemTypeAssembly, Status: store.StatusActive},
		{ID: "0400", ParentID: ptr("0200"), Type: store.ItemTypeAssembly, Status: store.StatusActive},
		{ID: "0401", ParentID: ptr("0400"), Type: store.ItemTypePart, Status: store.StatusActive},
	})
}

func TestIsStrictDescendant(t *testing.T) {
	po := tree().ParentOf()
	for _, c := range []struct {
		node, anc string
		want      bool
	}{
		{"0401", "0000", true}, {"0401", "0200", true}, {"0401", "0400", true},
		{"0401", "0300", false}, {"0200", "0400", false}, {"0200", "0200", false},
		{"0000", "0000", false}, {"0000", "0200", false}, {"missing", "0000", false},
	} {
		if got := bom.IsStrictDescendant(c.node, c.anc, po); got != c.want {
			t.Errorf("IsStrictDescendant(%s, %s) = %v, want %v", c.node, c.anc, got, c.want)
		}
	}
	// A loop in the data must end the walk.
	loop := bom.NewItems([]store.Item{{ID: "a", ParentID: ptr("b")}, {ID: "b", ParentID: ptr("a")}})
	if bom.IsStrictDescendant("a", "z", loop.ParentOf()) {
		t.Error("loop reported as descendant")
	}
}

func TestDraftProblems(t *testing.T) {
	items := tree()
	if got := bom.DraftProblems(nil, items); len(got) != 1 || got[0].Code != bom.ProblemEmptyBOM {
		t.Fatalf("empty draft: %+v", got)
	}
	lines := []store.BOMLine{
		{ID: "l1", ParentItemID: "0200", ChildKind: store.ChildItem, ChildID: "0401"},
		{ID: "l2", ParentItemID: "0300", ChildKind: store.ChildItem, ChildID: "0401"}, // outside
		{ID: "l3", ParentItemID: "0200", ChildKind: store.ChildCustom, ChildID: "c1"},
	}
	got := bom.DraftProblems(lines, items)
	if len(got) != 1 || got[0].Code != bom.ProblemOutsideSubtree ||
		!slices.Equal(got[0].LineIDs, []string{"l2"}) || !slices.Equal(got[0].ItemIDs, []string{"0401"}) {
		t.Fatalf("outside: %+v", got)
	}
	items["0401"].Status = store.StatusObsolete
	items["0200"].Status = store.StatusObsolete
	got = bom.DraftProblems(lines, items)
	if len(got) != 2 || got[0].Code != bom.ProblemObsoleteReference ||
		!slices.Equal(got[0].LineIDs, []string{"l1", "l2", "l3"}) ||
		!slices.Equal(got[0].ItemIDs, []string{"0200", "0401"}) {
		t.Fatalf("obsolete: %+v", got)
	}
	if codes := bom.LineProblems(&lines[2], items); !slices.Equal(codes, []string{bom.ProblemObsoleteReference}) {
		t.Fatalf("custom line under obsolete parent: %v", codes)
	}
	if codes := bom.LineProblems(&lines[0], tree()); len(codes) != 0 {
		t.Fatalf("clean line: %v", codes)
	}
}

func TestBrokenByMove(t *testing.T) {
	items := tree()
	lines := []store.BOMLine{
		{ID: "l1", ParentItemID: "0200", ChildKind: store.ChildItem, ChildID: "0401"},
		{ID: "l2", ParentItemID: "0000", ChildKind: store.ChildItem, ChildID: "0401"},
		{ID: "l3", ParentItemID: "0200", ChildKind: store.ChildCustom, ChildID: "0401"},
		{ID: "l4", ParentItemID: "0300", ChildKind: store.ChildItem, ChildID: "0401"}, // already illegal
	}
	got := bom.BrokenByMove(lines, items.ParentOf(), "0400", "0300")
	if len(got) != 1 || got[0].ID != "l1" {
		t.Fatalf("move 0400 under 0300: %+v", got)
	}
	if got := bom.BrokenByMove(lines, items.ParentOf(), "0400", "0200"); len(got) != 0 {
		t.Fatalf("no-op move: %+v", got)
	}
}
