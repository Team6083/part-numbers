package numbering_test

import (
	"testing"

	"github.com/team6083/part-numbers/internal/numbering"
	"github.com/team6083/part-numbers/internal/scheme"
)

func sp(s string) *string { return &s }

// Reference example tree. IDs equal the codes.
func exampleTree() []numbering.Node {
	return []numbering.Node{
		{ID: "A-0000", Type: scheme.Assembly, Code: "A-0000"},
		{ID: "P-0001", ParentID: sp("A-0000"), Type: scheme.Part, Code: "P-0001"},
		{ID: "A-0200", ParentID: sp("A-0000"), Type: scheme.Assembly, Code: "A-0200"},
		{ID: "P-0201", ParentID: sp("A-0200"), Type: scheme.Part, Code: "P-0201"},
		{ID: "A-0300", ParentID: sp("A-0000"), Type: scheme.Assembly, Code: "A-0300"},
		{ID: "A-0400", ParentID: sp("A-0200"), Type: scheme.Assembly, Code: "A-0400"},
		{ID: "P-0401", ParentID: sp("A-0400"), Type: scheme.Part, Code: "P-0401"},
	}
}

func resolver(nodes []numbering.Node) func(string) (numbering.Node, bool) {
	m := map[string]numbering.Node{}
	for _, n := range nodes {
		m[n.ID] = n
	}
	return func(id string) (numbering.Node, bool) { n, ok := m[id]; return n, ok }
}

func TestFolderPaths(t *testing.T) {
	const p = "6083-23"
	want := map[string]string{
		"A-0000": "",
		"P-0001": "",
		"A-0200": "6083-23-A-0200",
		"P-0201": "6083-23-A-0200",
		"A-0400": "6083-23-A-0200/6083-23-A-0400",
		"P-0401": "6083-23-A-0200/6083-23-A-0400",
		"A-0300": "6083-23-A-0300",
	}
	nodes := exampleTree()
	all, err := numbering.FolderPaths(nodes, p)
	if err != nil {
		t.Fatal(err)
	}
	get := resolver(nodes)
	for _, n := range nodes {
		one, err := numbering.FolderPath(n, p, get)
		if err != nil {
			t.Fatal(err)
		}
		if one != want[n.ID] || all[n.ID] != want[n.ID] {
			t.Errorf("%s: FolderPath=%q FolderPaths=%q want %q", n.ID, one, all[n.ID], want[n.ID])
		}
	}
}

func TestFolderPathsOrderIndependent(t *testing.T) {
	nodes := exampleTree()
	for i, j := 0, len(nodes)-1; i < j; i, j = i+1, j-1 {
		nodes[i], nodes[j] = nodes[j], nodes[i]
	}
	all, err := numbering.FolderPaths(nodes, "x-y")
	if err != nil || all["P-0401"] != "x-y-A-0200/x-y-A-0400" {
		t.Fatalf("%v %v", err, all)
	}
}

func TestFolderPathAfterReparent(t *testing.T) {
	nodes := exampleTree()
	for i := range nodes {
		if nodes[i].ID == "A-0400" {
			nodes[i].ParentID = sp("A-0300") // 0400: 0200 -> 0300
		}
	}
	all, err := numbering.FolderPaths(nodes, "6083-23")
	if err != nil {
		t.Fatal(err)
	}
	const want = "6083-23-A-0300/6083-23-A-0400"
	if all["A-0400"] != want || all["P-0401"] != want {
		t.Fatalf("%v", all)
	}
	if all["P-0201"] != "6083-23-A-0200" {
		t.Fatal("unrelated path changed")
	}
}

func TestFolderPathBrokenTree(t *testing.T) {
	nodes := []numbering.Node{
		{ID: "a", ParentID: sp("b"), Type: scheme.Assembly, Code: "A-0100"},
		{ID: "b", ParentID: sp("a"), Type: scheme.Assembly, Code: "A-0200"},
		{ID: "c", ParentID: sp("zzz"), Type: scheme.Assembly, Code: "A-0300"},
	}
	if _, err := numbering.FolderPaths(nodes[:2], "p-q"); err == nil {
		t.Fatal("cycle must error")
	}
	if _, err := numbering.FolderPaths(nodes[2:], "p-q"); err == nil {
		t.Fatal("missing parent must error")
	}
	get := resolver(nodes)
	if _, err := numbering.FolderPath(nodes[0], "p-q", get); err == nil {
		t.Fatal("cycle must error")
	}
	if _, err := numbering.FolderPath(nodes[2], "p-q", get); err == nil {
		t.Fatal("missing parent must error")
	}
}

func TestWouldCycle(t *testing.T) {
	get := resolver(exampleTree())
	parentOf := func(id string) (*string, bool) { n, ok := get(id); return n.ParentID, ok }
	tests := []struct {
		name, item, newParent string
		want                  bool
	}{
		{"0200 under 0400 (descendant)", "A-0200", "A-0400", true},
		{"0200 under itself", "A-0200", "A-0200", true},
		{"0400 under 0300", "A-0400", "A-0300", false},
		{"0400 under 0000", "A-0400", "A-0000", false},
		{"0200 under 0300", "A-0200", "A-0300", false},
	}
	for _, tt := range tests {
		if got := numbering.WouldCycle(tt.item, tt.newParent, parentOf); got != tt.want {
			t.Errorf("%s: got %v", tt.name, got)
		}
	}
}
