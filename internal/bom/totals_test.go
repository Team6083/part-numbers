package bom_test

import (
	"fmt"
	"math"
	"testing"

	"github.com/team6083/part-numbers/internal/bom"
	"github.com/team6083/part-numbers/internal/store"
)

func line(parent, kind, child string, qty int) store.BOMLine {
	return store.BOMLine{
		ID: fmt.Sprintf("%s>%s", parent, child), ParentItemID: parent, ChildKind: kind, ChildID: child, Quantity: qty,
	}
}

func asm(id string, parent *string) store.Item {
	return store.Item{ID: id, ParentID: parent, Type: store.ItemTypeAssembly, Status: store.StatusActive}
}

func part(id string, parent *string, material *string) store.Item {
	return store.Item{ID: id, ParentID: parent, Type: store.ItemTypePart, Status: store.StatusActive, MaterialID: material}
}

func iptr(n int) *int { return &n }

func mustTotal(t *testing.T, r bom.Result, id string, want int64) bom.Amount {
	t.Helper()
	a, ok := r.Items[id]
	if !ok || a.Total != want {
		t.Fatalf("item %s: %+v (present %v), want total %d", id, a, ok, want)
	}
	return a
}

func TestTotalsSwerveExample(t *testing.T) {
	// 0000 uses 0100 x1; 0100 uses 0700 x4 and bearing B x2; 0700 uses bearing B x3.
	r := bom.Calculate(bom.Input{
		Items: []store.Item{asm("0000", nil), asm("0100", ptr("0000")), asm("0700", ptr("0100"))},
		Lines: []store.BOMLine{
			line("0000", store.ChildItem, "0100", 1),
			line("0100", store.ChildItem, "0700", 4),
			line("0100", store.ChildPartbook, "bearingB", 2),
			line("0700", store.ChildPartbook, "bearingB", 3),
		},
	})
	if got := r.Purchased[bom.PurchasedKey{Kind: store.ChildPartbook, ID: "bearingB"}]; got.Total != 14 || got.Required != 14 || got.SpareSource != bom.SpareNone {
		t.Fatalf("bearing: %+v", got)
	}
	mustTotal(t, r, "0000", 1)
	mustTotal(t, r, "0100", 1)
	mustTotal(t, r, "0700", 4)
}

func TestTotalsThreeLevels(t *testing.T) {
	r := bom.Calculate(bom.Input{
		Items: []store.Item{
			// Listed deepest first: the order of the input must not matter.
			part("0401", ptr("0400"), nil), asm("0400", ptr("0200")), asm("0200", ptr("0000")), asm("0000", nil),
		},
		Lines: []store.BOMLine{
			line("0400", store.ChildItem, "0401", 2),
			line("0200", store.ChildItem, "0400", 3),
			line("0000", store.ChildItem, "0200", 2),
		},
	})
	mustTotal(t, r, "0401", 12)
	mustTotal(t, r, "0400", 6)
}

func TestTotalsDisconnectedSubtreeIsZero(t *testing.T) {
	// 0200 is not used by 0000, so neither it nor what it uses is needed.
	r := bom.Calculate(bom.Input{
		Items: []store.Item{asm("0000", nil), asm("0200", ptr("0000")), asm("0400", ptr("0200")), part("0401", ptr("0400"), ptr("pla"))},
		Lines: []store.BOMLine{
			line("0200", store.ChildItem, "0400", 3),
			line("0400", store.ChildItem, "0401", 2),
			line("0400", store.ChildCustom, "c1", 5),
		},
		Rules:     []store.SpareRule{{TargetKind: store.RuleMaterial, TargetID: "pla", RatioPct: 100, Add: 3, Min: 3}},
		Overrides: []store.BOMOverride{{TargetKind: store.ChildItem, TargetID: "0401", Spares: iptr(7)}},
	})
	for _, id := range []string{"0200", "0400", "0401"} {
		a := mustTotal(t, r, id, 0)
		if a.Spares != 0 || a.Required != 0 || a.SpareSource != bom.SpareNone {
			t.Fatalf("%s: %+v", id, a)
		}
	}
	if c := r.Purchased[bom.PurchasedKey{Kind: store.ChildCustom, ID: "c1"}]; c.Total != 0 || c.Spares != 0 || c.SpareSource != bom.SpareNone {
		t.Fatalf("custom: %+v", c)
	}
	mustTotal(t, r, "0000", 1)
}

func TestTotalsIgnoreIllegalLinesAndCountObsolete(t *testing.T) {
	obsolete := part("0401", ptr("0400"), nil)
	obsolete.Status = store.StatusObsolete
	r := bom.Calculate(bom.Input{
		Items: []store.Item{asm("0000", nil), asm("0200", ptr("0000")), asm("0300", ptr("0000")), asm("0400", ptr("0200")), obsolete},
		Lines: []store.BOMLine{
			line("0000", store.ChildItem, "0200", 1),
			line("0200", store.ChildItem, "0400", 1),
			line("0400", store.ChildItem, "0401", 2),
			// Illegal lines: 0300 is not above 0401, and 0400 is above 0200.
			line("0300", store.ChildItem, "0401", 100),
			line("0400", store.ChildItem, "0200", 100),
		},
	})
	mustTotal(t, r, "0401", 2) // an obsolete item still counts
	mustTotal(t, r, "0200", 1)
}

func TestSpareRules(t *testing.T) {
	items := []store.Item{
		asm("0000", nil), asm("0100", ptr("0000")),
		part("pla", ptr("0100"), ptr("m-pla")), part("alu", ptr("0100"), ptr("m-alu")), part("none", ptr("0100"), nil),
	}
	lines := []store.BOMLine{
		line("0100", store.ChildItem, "pla", 2),
		line("0100", store.ChildItem, "alu", 2),
		line("0100", store.ChildItem, "none", 2),
		line("0000", store.ChildItem, "0100", 1),
	}
	rules := []store.SpareRule{
		{TargetKind: store.RuleMaterial, TargetID: "m-pla", RatioPct: 100, Add: 0, Min: 1},
		{TargetKind: store.RuleMaterial, TargetID: "m-alu", RatioPct: 10, Add: 1, Min: 0},
	}

	t.Run("rule by material", func(t *testing.T) {
		r := bom.Calculate(bom.Input{Items: items, Lines: lines, Rules: rules})
		if a := r.Items["pla"]; a.Spares != 2 || a.Required != 4 || a.SpareSource != bom.SpareRule {
			t.Fatalf("pla: %+v", a) // 2 * 1.0 = 2
		}
		if a := r.Items["alu"]; a.Spares != 2 || a.SpareSource != bom.SpareRule { // ceil(0.2)+1
			t.Fatalf("alu: %+v", a)
		}
		if a := r.Items["none"]; a.Spares != 0 || a.SpareSource != bom.SpareNone || a.MaterialID != nil {
			t.Fatalf("none: %+v", a)
		}
		// Assemblies never have spares.
		if a := r.Items["0100"]; a.Spares != 0 || a.SpareSource != bom.SpareNone {
			t.Fatalf("assembly: %+v", a)
		}
	})
	t.Run("override beats rule, even zero", func(t *testing.T) {
		ov := []store.BOMOverride{{TargetKind: store.ChildItem, TargetID: "pla", Spares: iptr(0)}}
		r := bom.Calculate(bom.Input{Items: items, Lines: lines, Rules: rules, Overrides: ov})
		if a := r.Items["pla"]; a.Spares != 0 || a.Required != 2 || a.SpareSource != bom.SpareOverride {
			t.Fatalf("%+v", a)
		}
	})
	t.Run("override material switches the rule", func(t *testing.T) {
		ov := []store.BOMOverride{{TargetKind: store.ChildItem, TargetID: "pla", MaterialID: ptr("m-alu")}}
		r := bom.Calculate(bom.Input{Items: items, Lines: lines, Rules: rules, Overrides: ov})
		a := r.Items["pla"]
		if a.Spares != 2 || a.SpareSource != bom.SpareRule || a.MaterialID == nil || *a.MaterialID != "m-alu" {
			t.Fatalf("%+v", a)
		}
		// A part with no material gets one from an override.
		ov = []store.BOMOverride{{TargetKind: store.ChildItem, TargetID: "none", MaterialID: ptr("m-pla")}}
		r = bom.Calculate(bom.Input{Items: items, Lines: lines, Rules: rules, Overrides: ov})
		if a := r.Items["none"]; a.Spares != 2 || a.SpareSource != bom.SpareRule {
			t.Fatalf("%+v", a)
		}
	})
	t.Run("material override without a spares number keeps the rule lookup", func(t *testing.T) {
		ov := []store.BOMOverride{{TargetKind: store.ChildItem, TargetID: "pla", MaterialID: ptr("m-unruled")}}
		r := bom.Calculate(bom.Input{Items: items, Lines: lines, Rules: rules, Overrides: ov})
		if a := r.Items["pla"]; a.Spares != 0 || a.SpareSource != bom.SpareNone {
			t.Fatalf("%+v", a)
		}
	})
}

func TestSpareRulePartbookCategoryNearestWins(t *testing.T) {
	in := bom.Input{
		Items: []store.Item{asm("0000", nil)},
		Lines: []store.BOMLine{
			line("0000", store.ChildPartbook, "flange", 10),
			line("0000", store.ChildPartbook, "plain", 10),
			line("0000", store.ChildPartbook, "other", 10),
			line("0000", store.ChildPartbook, "nocat", 10),
		},
		CategoryPaths: map[string][]string{
			"flange": {"mech", "bearing", "flange-bearing"},
			"plain":  {"mech", "bearing", "ball-bearing"},
			"other":  {"mech", "fastener"},
		},
		Rules: []store.SpareRule{
			{TargetKind: store.RulePartbookCategory, TargetID: "bearing", RatioPct: 10, Add: 0, Min: 0},
			{TargetKind: store.RulePartbookCategory, TargetID: "flange-bearing", RatioPct: 50, Add: 0, Min: 0},
			// A rule of another kind with the same id must not match.
			{TargetKind: store.RuleMaterial, TargetID: "fastener", RatioPct: 100, Add: 0, Min: 0},
		},
	}
	r := bom.Calculate(in)
	get := func(id string) bom.Amount { return r.Purchased[bom.PurchasedKey{Kind: store.ChildPartbook, ID: id}] }
	if a := get("flange"); a.Spares != 5 || a.SpareSource != bom.SpareRule {
		t.Fatalf("flange: %+v", a) // its own category's rule
	}
	if a := get("plain"); a.Spares != 1 || a.SpareSource != bom.SpareRule {
		t.Fatalf("plain: %+v", a) // inherited from bearing
	}
	for _, id := range []string{"other", "nocat"} {
		if a := get(id); a.Spares != 0 || a.SpareSource != bom.SpareNone || a.Required != 10 {
			t.Fatalf("%s: %+v", id, a)
		}
	}
	// A partbook override beats the category rule.
	in.Overrides = []store.BOMOverride{{TargetKind: store.ChildPartbook, TargetID: "flange", Spares: iptr(1)}}
	r = bom.Calculate(in)
	if a := get("flange"); a.Spares != 1 || a.SpareSource != bom.SpareOverride {
		t.Fatalf("override: %+v", a)
	}
}

func TestSpareFormula(t *testing.T) {
	// ratio 0.5, add 0, min 1.
	rule := bom.Rule{Ratio: 50, Add: 0, Min: 1}
	for total, want := range map[int64]int64{0: 0, 1: 1, 3: 2, 10: 5} {
		if got := rule.Spares(total); got != want {
			t.Errorf("total %d: spares %d, want %d", total, got, want)
		}
	}
	// The same through Calculate, with totals 1, 3 and 10.
	items := []store.Item{asm("0000", nil)}
	var lines []store.BOMLine
	for _, q := range []int{1, 3, 10} {
		id := fmt.Sprintf("c%d", q)
		lines = append(lines, line("0000", store.ChildPartbook, id, q))
	}
	paths := map[string][]string{"c1": {"cat"}, "c3": {"cat"}, "c10": {"cat"}}
	r := bom.Calculate(bom.Input{Items: items, Lines: lines, CategoryPaths: paths,
		Rules: []store.SpareRule{{TargetKind: store.RulePartbookCategory, TargetID: "cat", RatioPct: 50, Min: 1}}})
	for q, want := range map[int]int64{1: 1, 3: 2, 10: 5} {
		a := r.Purchased[bom.PurchasedKey{Kind: store.ChildPartbook, ID: fmt.Sprintf("c%d", q)}]
		if a.Total != int64(q) || a.Spares != want || a.Required != int64(q)+want {
			t.Errorf("total %d: %+v, want spares %d", q, a, want)
		}
	}
	// ceil is exact at hundredths: 0.07 * 100 = 7, 0.07 * 101 -> 8.
	if got := (bom.Rule{Ratio: 7}).Spares(100); got != 7 {
		t.Errorf("0.07 of 100 = %d", got)
	}
	if got := (bom.Rule{Ratio: 7}).Spares(101); got != 8 {
		t.Errorf("0.07 of 101 = %d", got)
	}
	// add and min.
	if got := (bom.Rule{Ratio: 0, Add: 2, Min: 5}).Spares(4); got != 5 {
		t.Errorf("min: %d", got)
	}
	if got := (bom.Rule{Ratio: 100, Add: 2, Min: 1}).Spares(4); got != 6 {
		t.Errorf("add: %d", got)
	}
}

func TestTotalsSaturate(t *testing.T) {
	// 12 levels of x9999 would overflow int64 (9999^12 > 9e47).
	items := []store.Item{asm("a0", nil)}
	var lines []store.BOMLine
	for i := 1; i <= 12; i++ {
		items = append(items, asm(fmt.Sprintf("a%d", i), ptr(fmt.Sprintf("a%d", i-1))))
		lines = append(lines, line(fmt.Sprintf("a%d", i-1), store.ChildItem, fmt.Sprintf("a%d", i), 9999))
	}
	lines = append(lines, line("a12", store.ChildPartbook, "p", 9999))
	r := bom.Calculate(bom.Input{Items: items, Lines: lines, CategoryPaths: map[string][]string{"p": {"c"}},
		Rules: []store.SpareRule{{TargetKind: store.RulePartbookCategory, TargetID: "c", RatioPct: 1000, Add: 9999, Min: 9999}}})
	a := r.Purchased[bom.PurchasedKey{Kind: store.ChildPartbook, ID: "p"}]
	if a.Total != bom.MaxTotal || a.Spares <= 0 || a.Required < a.Total || a.Required > math.MaxInt64/2 {
		t.Fatalf("%+v", a)
	}
}

func TestRatio(t *testing.T) {
	for lit, want := range map[string]bom.Ratio{"0": 0, "0.5": 50, "1": 100, "1.0": 100, "0.05": 5, "0.50": 50, "10": 1000, "10.00": 1000, "5e-1": 50, "1E0": 100, "-0": 0} {
		got, ok, _ := bom.ParseRatio([]byte(lit))
		if !ok || got != want {
			t.Errorf("ParseRatio(%q) = %d, %v; want %d", lit, got, ok, want)
		}
	}
	for lit, inRange := range map[string]bool{
		"0.001": true, "0.555": true, "1e-3": true, "": true, `"1"`: true, "abc": true, "1/2": true, "0x10": true, "1_0": true,
		"+1": true, ".5": true, "true": true, "null": true, "[]": true,
		"-0.01": false, "10.01": false, "11": false, "1e2": false,
	} {
		_, ok, in := bom.ParseRatio([]byte(lit))
		if ok || in != inRange {
			t.Errorf("ParseRatio(%q): ok=%v inRange=%v, want rejected, inRange=%v", lit, ok, in, inRange)
		}
	}
	for r, want := range map[bom.Ratio]string{0: "0", 50: "0.5", 100: "1", 5: "0.05", 1000: "10", 125: "1.25", 110: "1.1"} {
		if r.String() != want {
			t.Errorf("Ratio(%d) = %s, want %s", r, r.String(), want)
		}
	}
}

func BenchmarkCalculate500Lines(b *testing.B) {
	items := []store.Item{asm("top", nil)}
	var lines []store.BOMLine
	var rules []store.SpareRule
	for i := 0; i < 10; i++ {
		a := fmt.Sprintf("a%d", i)
		items = append(items, asm(a, ptr("top")))
		lines = append(lines, line("top", store.ChildItem, a, 2))
		for j := 0; j < 10; j++ {
			p := fmt.Sprintf("p%d-%d", i, j)
			items = append(items, part(p, ptr(a), ptr(fmt.Sprintf("m%d", j))))
			lines = append(lines, line(a, store.ChildItem, p, 3), line("top", store.ChildItem, p, 1))
		}
		for j := 0; j < 29; j++ {
			lines = append(lines, line(a, store.ChildPartbook, fmt.Sprintf("pb%d", j), 2))
		}
	}
	for j := 0; j < 10; j++ {
		rules = append(rules, store.SpareRule{TargetKind: store.RuleMaterial, TargetID: fmt.Sprintf("m%d", j), RatioPct: 20, Min: 1})
	}
	paths := map[string][]string{}
	for j := 0; j < 29; j++ {
		paths[fmt.Sprintf("pb%d", j)] = []string{"c1", "c2", "c3"}
	}
	for len(lines) < 500 {
		lines = append(lines, line("top", store.ChildCustom, fmt.Sprintf("c%d", len(lines)), 1))
	}
	if len(lines) != 500 {
		b.Fatalf("%d lines", len(lines))
	}
	in := bom.Input{Items: items, Lines: lines, Rules: rules, CategoryPaths: paths}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		bom.Calculate(in)
	}
}
