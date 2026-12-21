package numbering

import (
	"errors"
	"fmt"
	"strings"

	"github.com/team6083/part-numbers/internal/scheme"
)

// Node is the part of an item the tree functions need.
type Node struct {
	ID       string
	ParentID *string
	Type     scheme.ItemType
	Code     string
}

// FullNumber is prefix + "-" + code.
func FullNumber(prefix, code string) string { return prefix + "-" + code }

// ErrBrokenTree: a parent is missing or the parent chain loops.
var ErrBrokenTree = errors.New("numbering: broken item tree")

// FolderPath computes the folder of item (spec 4.1). get resolves any node by
// id; prefix is the project's current prefix.
func FolderPath(item Node, prefix string, get func(id string) (Node, bool)) (string, error) {
	cur := item
	if item.Type == scheme.Part {
		if item.ParentID == nil {
			return "", nil
		}
		p, ok := get(*item.ParentID)
		if !ok {
			return "", fmt.Errorf("%w: parent %s of %s", ErrBrokenTree, *item.ParentID, item.ID)
		}
		cur = p
	}
	var names []string // from the item upwards
	seen := map[string]bool{}
	for cur.ParentID != nil { // stops at the top assembly
		if seen[cur.ID] {
			return "", fmt.Errorf("%w: cycle at %s", ErrBrokenTree, cur.ID)
		}
		seen[cur.ID] = true
		names = append(names, FullNumber(prefix, cur.Code))
		p, ok := get(*cur.ParentID)
		if !ok {
			return "", fmt.Errorf("%w: parent %s of %s", ErrBrokenTree, *cur.ParentID, cur.ID)
		}
		cur = p
	}
	for i, j := 0, len(names)-1; i < j; i, j = i+1, j-1 {
		names[i], names[j] = names[j], names[i]
	}
	return strings.Join(names, "/"), nil
}

// FolderPaths computes the folder path of every node in one pass (memoized,
// linear in the number of nodes). The result is keyed by node ID.
func FolderPaths(nodes []Node, prefix string) (map[string]string, error) {
	byID := make(map[string]Node, len(nodes))
	for _, n := range nodes {
		byID[n.ID] = n
	}
	out := make(map[string]string, len(nodes))
	// dir returns the folder an item's children (parts and assemblies)
	// live in, i.e. the assembly's own path; for the top assembly "".
	var dir func(id string, depth int) (string, error)
	dir = func(id string, depth int) (string, error) {
		n, ok := byID[id]
		if !ok || depth > len(nodes) {
			return "", fmt.Errorf("%w: at %s", ErrBrokenTree, id)
		}
		if n.ParentID == nil {
			return "", nil
		}
		if p, done := out[id]; done && n.Type == scheme.Assembly {
			return p, nil
		}
		parent, err := dir(*n.ParentID, depth+1)
		if err != nil {
			return "", err
		}
		own := FullNumber(prefix, n.Code)
		if parent != "" {
			own = parent + "/" + own
		}
		out[id] = own
		return own, nil
	}
	for _, n := range nodes {
		switch {
		case n.ParentID == nil:
			out[n.ID] = ""
		case n.Type == scheme.Assembly:
			if _, err := dir(n.ID, 0); err != nil {
				return nil, err
			}
		default:
			p, err := dir(*n.ParentID, 0)
			if err != nil {
				return nil, err
			}
			out[n.ID] = p
		}
	}
	return out, nil
}

// WouldCycle reports whether making newParentID the parent of itemID creates
// a cycle: newParentID == itemID, or newParentID is a descendant of itemID.
// parentOf returns the parent id of a node (nil for the top) and whether the
// node exists. An existing loop in the data is also reported as a cycle.
func WouldCycle(itemID, newParentID string, parentOf func(id string) (parent *string, ok bool)) bool {
	seen := map[string]bool{}
	cur := newParentID
	for {
		if cur == itemID || seen[cur] {
			return true
		}
		seen[cur] = true
		p, ok := parentOf(cur)
		if !ok || p == nil {
			return false
		}
		cur = *p
	}
}
