package bom

import (
	"bytes"
	"math/big"
	"slices"
	"strconv"
	"strings"

	"github.com/team6083/part-numbers/internal/store"
)

// Where the spares of a thing come from.
const (
	SpareOverride = "override"
	SpareRule     = "rule"
	SpareNone     = "none"
)

// MaxTotal is the largest total reported. Quantities multiply down the tree,
// so a deep draft can exceed any integer; a total that would go beyond
// MaxTotal stays at MaxTotal. The cap keeps every total exactly representable
// as a JSON number and keeps total*ratio inside int64.
const MaxTotal int64 = 1_000_000_000_000_000

// Ratio is a spare ratio in hundredths: 50 is 0.5. Rules store it as an
// integer so that no floating point number is ever rounded.
type Ratio int

const (
	// MaxRatio is the largest ratio, 10.
	MaxRatio Ratio = 1000
)

// ParseRatio reads a JSON number literal (such as 0.5, 1, 0.05 or 5e-1) as a
// ratio of 0 to 10 with at most two decimals. ok is false for anything else,
// including a number with a third non-zero decimal and a number out of range;
// inRange tells the two apart.
func ParseRatio(lit []byte) (r Ratio, ok, inRange bool) {
	lit = bytes.TrimSpace(lit)
	if len(lit) == 0 || len(lit) > 32 || (lit[0] != '-' && (lit[0] < '0' || lit[0] > '9')) {
		return 0, false, true
	}
	// Only the characters of a JSON number: Rat.SetString would also take
	// fractions and base prefixes.
	if bytes.IndexFunc(lit, func(c rune) bool { return !strings.ContainsRune("0123456789-+.eE", c) }) >= 0 {
		return 0, false, true
	}
	x, good := new(big.Rat).SetString(string(lit))
	if !good {
		return 0, false, true
	}
	x.Mul(x, big.NewRat(100, 1))
	if !x.IsInt() {
		return 0, false, true
	}
	n := x.Num()
	if n.Sign() < 0 || n.Cmp(big.NewInt(int64(MaxRatio))) > 0 {
		return 0, false, false
	}
	return Ratio(n.Int64()), true, true
}

// String is the shortest decimal form: 0.5, 1, 0.05, 10.
func (r Ratio) String() string {
	whole, frac := int(r)/100, int(r)%100
	s := strconv.Itoa(whole)
	if frac == 0 {
		return s
	}
	f := strconv.Itoa(frac + 100)[1:]
	if f[1] == '0' {
		f = f[:1]
	}
	return s + "." + f
}

// MarshalJSON writes the ratio as a JSON number.
func (r Ratio) MarshalJSON() ([]byte, error) { return []byte(r.String()), nil }

// Spares is max(min, ceil(total*ratio)+add) in integer math.
func (rule Rule) Spares(total int64) int64 {
	if total <= 0 {
		return 0
	}
	if total > MaxTotal {
		total = MaxTotal
	}
	c := (total*int64(rule.Ratio) + 99) / 100
	return max(int64(rule.Min), c+int64(rule.Add))
}

// Rule is the numbers of one spare rule.
type Rule struct {
	Ratio    Ratio
	Add, Min int
}

// PurchasedKey identifies a purchased thing: a partbook part or a custom part.
type PurchasedKey struct {
	Kind string // store.ChildPartbook or store.ChildCustom
	ID   string
}

// Input is everything the calculation reads. Items must be the items of one
// project; every other collection must be of the same project.
type Input struct {
	Items     []store.Item
	Lines     []store.BOMLine
	Overrides []store.BOMOverride
	Rules     []store.SpareRule
	// CategoryPaths maps a partbook part id to the ids of its category chain,
	// from the top-level category down to its own. A part without an entry has
	// no category and so no rule.
	CategoryPaths map[string][]string
}

// Amount is the result for one item or one purchased thing.
type Amount struct {
	Total    int64
	Spares   int64
	Required int64 // Total + Spares
	// SpareSource is SpareOverride, SpareRule or SpareNone.
	SpareSource string
	// MaterialID is the effective material of an item: the override's, else
	// the item's own. It is nil for anything that is not a part and for
	// purchased things.
	MaterialID *string
}

// Result is the outcome of Calculate.
type Result struct {
	Items     map[string]Amount // by item id, for every item of the input
	Purchased map[PurchasedKey]Amount
}

type overrideKey struct{ kind, id string }

// Calculate computes totals, spares and required quantities.
//
// A top-level assembly (an assembly without a parent) has total 1. Any other
// thing has the sum, over the lines that use it, of quantity times the total
// of the line's assembly; a thing no path connects to a top-level assembly has
// total 0. Lines of obsolete items count like any other. An item line whose
// child is not below its assembly in the tree (a draft problem) is ignored,
// which also rules out loops.
func Calculate(in Input) Result {
	byID := make(map[string]*store.Item, len(in.Items))
	for i := range in.Items {
		byID[in.Items[i].ID] = &in.Items[i]
	}
	items := Items(byID)
	parentOf := items.ParentOf()

	// Items by depth: a strict descendant is always deeper than its
	// ancestor, so a line's assembly is final before its child is read.
	depth := make(map[string]int, len(byID))
	var depthOf func(id string, guard int) int
	depthOf = func(id string, guard int) int {
		if d, ok := depth[id]; ok {
			return d
		}
		it := byID[id]
		d := 0
		if it != nil && it.ParentID != nil && guard < len(byID) {
			d = depthOf(*it.ParentID, guard+1) + 1
		}
		depth[id] = d
		return d
	}
	order := make([]*store.Item, 0, len(byID))
	for i := range in.Items {
		depthOf(in.Items[i].ID, 0)
		order = append(order, &in.Items[i])
	}
	slices.SortStableFunc(order, func(a, b *store.Item) int { return depth[a.ID] - depth[b.ID] })

	// Lines grouped by child, item lines only if legal.
	itemLines := map[string][]*store.BOMLine{}
	var purchasedLines []*store.BOMLine
	for i := range in.Lines {
		l := &in.Lines[i]
		switch l.ChildKind {
		case store.ChildItem:
			if IsStrictDescendant(l.ChildID, l.ParentItemID, parentOf) {
				itemLines[l.ChildID] = append(itemLines[l.ChildID], l)
			}
		case store.ChildPartbook, store.ChildCustom:
			purchasedLines = append(purchasedLines, l)
		}
	}

	totals := make(map[string]int64, len(byID))
	for _, it := range order {
		if it.ParentID == nil {
			if it.Type == store.ItemTypeAssembly {
				totals[it.ID] = 1
			}
			continue
		}
		var t int64
		for _, l := range itemLines[it.ID] {
			t = satAdd(t, satMul(int64(l.Quantity), totals[l.ParentItemID]))
		}
		totals[it.ID] = t
	}

	overrides := make(map[overrideKey]*store.BOMOverride, len(in.Overrides))
	for i := range in.Overrides {
		o := &in.Overrides[i]
		overrides[overrideKey{o.TargetKind, o.TargetID}] = o
	}
	rules := map[overrideKey]Rule{}
	for _, r := range in.Rules {
		rules[overrideKey{r.TargetKind, r.TargetID}] = Rule{Ratio: Ratio(r.RatioPct), Add: r.Add, Min: r.Min}
	}

	res := Result{Items: make(map[string]Amount, len(byID)), Purchased: map[PurchasedKey]Amount{}}
	for _, it := range order {
		a := Amount{Total: totals[it.ID], SpareSource: SpareNone}
		ov := overrides[overrideKey{store.ChildItem, it.ID}]
		if it.Type == store.ItemTypePart {
			a.MaterialID = it.MaterialID
			if ov != nil && ov.MaterialID != nil {
				a.MaterialID = ov.MaterialID
			}
		}
		if a.Total > 0 && it.Type != store.ItemTypeAssembly {
			var rule *Rule
			if a.MaterialID != nil {
				if r, ok := rules[overrideKey{store.RuleMaterial, *a.MaterialID}]; ok {
					rule = &r
				}
			}
			a.Spares, a.SpareSource = spares(a.Total, ov, rule)
		}
		a.Required = a.Total + a.Spares
		res.Items[it.ID] = a
	}

	purchasedTotals := map[PurchasedKey]int64{}
	for _, l := range purchasedLines {
		k := PurchasedKey{Kind: l.ChildKind, ID: l.ChildID}
		purchasedTotals[k] = satAdd(purchasedTotals[k], satMul(int64(l.Quantity), totals[l.ParentItemID]))
	}
	for k, total := range purchasedTotals {
		a := Amount{Total: total, SpareSource: SpareNone}
		if total > 0 {
			var rule *Rule
			if k.Kind == store.ChildPartbook {
				path := in.CategoryPaths[k.ID]
				for i := len(path) - 1; i >= 0; i-- {
					if r, ok := rules[overrideKey{store.RulePartbookCategory, path[i]}]; ok {
						rule = &r
						break
					}
				}
			}
			a.Spares, a.SpareSource = spares(total, overrides[overrideKey{k.Kind, k.ID}], rule)
		}
		a.Required = a.Total + a.Spares
		res.Purchased[k] = a
	}
	return res
}

// spares picks the spares of a thing with a positive total: the override's
// number if it has one, else the rule's, else none.
func spares(total int64, ov *store.BOMOverride, rule *Rule) (int64, string) {
	switch {
	case ov != nil && ov.Spares != nil:
		return int64(*ov.Spares), SpareOverride
	case rule != nil:
		return rule.Spares(total), SpareRule
	}
	return 0, SpareNone
}

func satAdd(a, b int64) int64 {
	if s := a + b; s < MaxTotal {
		return s
	}
	return MaxTotal
}

func satMul(a, b int64) int64 {
	if a == 0 || b == 0 {
		return 0
	}
	if b > MaxTotal/a {
		return MaxTotal
	}
	return min(a*b, MaxTotal)
}
