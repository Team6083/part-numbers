package scheme_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/team6083/part-numbers/internal/scheme"
	"github.com/team6083/part-numbers/internal/scheme/schemetest"
)

func alloc(t *testing.T, s scheme.Scheme, state scheme.Data, parent scheme.Item, typ scheme.ItemType) scheme.AllocateResult {
	t.Helper()
	res, err := s.Allocate(scheme.AllocateInput{State: state, Parent: parent, Type: typ})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestXXYYInit(t *testing.T) {
	s, _ := scheme.Default().Get("xxyy")
	res, err := s.Init()
	if err != nil {
		t.Fatal(err)
	}
	if res.TopCode != "A-0000" || res.State["nextAssemblyNo"] != int64(1) {
		t.Fatalf("%+v", res)
	}
}

func TestXXYYAllocationSequence(t *testing.T) {
	s, _ := scheme.Default().Get("xxyy")
	init, _ := s.Init()
	top := scheme.Item{Type: scheme.Assembly, Code: init.TopCode, Data: init.TopData}

	// first assembly 01, first part under it 0101
	a1 := alloc(t, s, init.State, top, scheme.Assembly)
	if a1.Code != "A-0100" || a1.State["nextAssemblyNo"] != int64(2) {
		t.Fatalf("%+v", a1)
	}
	asm1 := scheme.Item{Type: scheme.Assembly, Code: a1.Code, Data: a1.Data}
	p := alloc(t, s, a1.State, asm1, scheme.Part)
	if p.Code != "P-0101" || p.ParentData["nextPartNo"] != int64(2) {
		t.Fatalf("%+v", p)
	}

	// part under 0000 -> 0001
	p0 := alloc(t, s, a1.State, top, scheme.Part)
	if p0.Code != "P-0001" {
		t.Fatalf("%+v", p0)
	}

	// 0400 under 0200 -> part 0401 (parent is independent of its own parent)
	a2 := alloc(t, s, a1.State, top, scheme.Assembly) // XX=02
	a3 := alloc(t, s, a2.State, asm1, scheme.Assembly)
	a4 := alloc(t, s, a3.State, asm1, scheme.Assembly)
	if a4.Code != "A-0400" {
		t.Fatalf("a4=%s", a4.Code)
	}
	p4 := alloc(t, s, a4.State, scheme.Item{Type: scheme.Assembly, Code: a4.Code, Data: a4.Data}, scheme.Part)
	if p4.Code != "P-0401" || !reflect.DeepEqual(p4.Data, scheme.Data{"assemblyNo": int64(4), "partNo": int64(1)}) {
		t.Fatalf("%+v", p4)
	}
}

// Parts and multibody parts share the parent's sequence: under 0400, P, M, P
// give 0401, 0402, 0403.
func TestXXYYMultibodyAllocation(t *testing.T) {
	s, _ := scheme.Default().Get("xxyy")
	init, _ := s.Init()
	top := scheme.Item{Type: scheme.Assembly, Code: init.TopCode, Data: init.TopData}
	state := init.State
	var asm scheme.Item
	for i := 0; i < 4; i++ { // assemblies 01..04
		a := alloc(t, s, state, top, scheme.Assembly)
		state = a.State
		asm = scheme.Item{Type: scheme.Assembly, Code: a.Code, Data: a.Data}
	}
	if asm.Code != "A-0400" {
		t.Fatalf("asm %s", asm.Code)
	}
	var codes []string
	for _, typ := range []scheme.ItemType{scheme.Part, scheme.Multibody, scheme.Part} {
		r := alloc(t, s, state, asm, typ)
		codes = append(codes, r.Code)
		asm.Data = r.ParentData
		if pub := s.PublicData(r.Data); pub["assemblyNo"] != int64(4) {
			t.Fatalf("%v", pub)
		}
	}
	if !reflect.DeepEqual(codes, []string{"P-0401", "M-0402", "P-0403"}) {
		t.Fatalf("%v", codes)
	}

	// Directly under the top assembly it behaves like a part.
	if m := alloc(t, s, state, top, scheme.Multibody); m.Code != "M-0001" {
		t.Fatalf("%s", m.Code)
	}

	// A shared sequence also shares exhaustion.
	asm.Data = scheme.Data{"assemblyNo": int64(4), "nextPartNo": int64(100)}
	if _, err := s.Allocate(scheme.AllocateInput{State: state, Parent: asm, Type: scheme.Multibody}); !errors.Is(err, scheme.ErrExhausted) {
		t.Fatal(err)
	}
}

func TestXXYYAllocateDoesNotMutateInputs(t *testing.T) {
	s, _ := scheme.Default().Get("xxyy")
	state := scheme.Data{"nextAssemblyNo": int64(5)}
	pd := scheme.Data{"assemblyNo": int64(1), "nextPartNo": int64(3)}
	alloc(t, s, state, scheme.Item{Type: scheme.Assembly, Data: pd}, scheme.Part)
	alloc(t, s, state, scheme.Item{Type: scheme.Assembly, Data: pd}, scheme.Assembly)
	if state["nextAssemblyNo"] != int64(5) || pd["nextPartNo"] != int64(3) {
		t.Fatal("inputs mutated")
	}
}

func TestXXYYExhaustion(t *testing.T) {
	s, _ := scheme.Default().Get("xxyy")
	tests := []struct {
		name   string
		state  scheme.Data
		parent scheme.Data
		typ    scheme.ItemType
		ok     bool
		code   string
	}{
		{"assembly 99 ok", scheme.Data{"nextAssemblyNo": int64(99)}, scheme.Data{"assemblyNo": 0, "nextPartNo": 1}, scheme.Assembly, true, "A-9900"},
		{"assembly 100 exhausted", scheme.Data{"nextAssemblyNo": int32(100)}, scheme.Data{"assemblyNo": 0, "nextPartNo": 1}, scheme.Assembly, false, ""},
		{"part 99 ok", scheme.Data{"nextAssemblyNo": 1}, scheme.Data{"assemblyNo": 3, "nextPartNo": 99}, scheme.Part, true, "P-0399"},
		{"part 100 exhausted", scheme.Data{"nextAssemblyNo": 1}, scheme.Data{"assemblyNo": 3, "nextPartNo": float64(100)}, scheme.Part, false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stateBefore := map[string]any{}
			for k, v := range tt.state {
				stateBefore[k] = v
			}
			parentBefore := map[string]any{}
			for k, v := range tt.parent {
				parentBefore[k] = v
			}
			res, err := s.Allocate(scheme.AllocateInput{State: tt.state, Parent: scheme.Item{Type: scheme.Assembly, Data: tt.parent}, Type: tt.typ})
			if tt.ok {
				if err != nil || res.Code != tt.code {
					t.Fatalf("%v %+v", err, res)
				}
				return
			}
			if !errors.Is(err, scheme.ErrExhausted) {
				t.Fatalf("err = %v", err)
			}
			if !reflect.DeepEqual(map[string]any(tt.state), stateBefore) || !reflect.DeepEqual(map[string]any(tt.parent), parentBefore) {
				t.Fatal("state changed on exhaustion")
			}
		})
	}
}

func TestXXYYNumericTypes(t *testing.T) {
	s, _ := scheme.Default().Get("xxyy")
	for _, v := range []any{1, int32(1), int64(1), float64(1)} {
		res, err := s.Allocate(scheme.AllocateInput{
			State:  scheme.Data{"nextAssemblyNo": v},
			Parent: scheme.Item{Type: scheme.Assembly, Data: scheme.Data{"assemblyNo": v, "nextPartNo": v}},
			Type:   scheme.Part,
		})
		if err != nil || res.Code != "P-0101" {
			t.Fatalf("%T: %v %+v", v, err, res)
		}
	}
	if _, err := s.Allocate(scheme.AllocateInput{State: scheme.Data{"nextAssemblyNo": "x"}, Parent: scheme.Item{Type: scheme.Assembly}, Type: scheme.Assembly}); err == nil {
		t.Fatal("expected error for bad type")
	}
	if _, err := s.Allocate(scheme.AllocateInput{State: scheme.Data{"nextAssemblyNo": 1}, Parent: scheme.Item{Type: scheme.Part}, Type: scheme.Part}); err == nil {
		t.Fatal("expected error for part parent")
	}
}

func TestXXYYParse(t *testing.T) {
	s, _ := scheme.Default().Get("xxyy")
	tests := []struct {
		in   string
		ok   bool
		typ  scheme.ItemType
		code string
	}{
		{"P-0401", true, scheme.Part, "P-0401"},
		{"p-0401", true, scheme.Part, "P-0401"},
		{"a-0000", true, scheme.Assembly, "A-0000"},
		{"M-0402", true, scheme.Multibody, "M-0402"},
		{"m-0402", true, scheme.Multibody, "M-0402"},
		{"A-040", false, "", ""},
		{"A-04001", false, "", ""},
		{"X-0401", false, "", ""},
		{"P0401", false, "", ""},
		{"P-04a1", false, "", ""},
		{"", false, "", ""},
	}
	for _, tt := range tests {
		res, ok := s.Parse(tt.in)
		if ok != tt.ok || (ok && (res.Type != tt.typ || !res.TypeKnown || res.Code != tt.code)) {
			t.Errorf("Parse(%q) = %+v, %v", tt.in, res, ok)
		}
	}
}

func TestXXYYReparentAndPublicData(t *testing.T) {
	s, _ := scheme.Default().Get("xxyy")
	if !s.CanReparent(scheme.Item{Type: scheme.Assembly}) || s.CanReparent(scheme.Item{Type: scheme.Part}) ||
		s.CanReparent(scheme.Item{Type: scheme.Multibody}) {
		t.Fatal("reparent rules")
	}
	got := s.PublicData(scheme.Data{"assemblyNo": int32(4), "partNo": float64(0), "nextPartNo": 3})
	want := scheme.Data{"assemblyNo": int64(4), "partNo": int64(0)}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%v", got)
	}
}

func TestValidators(t *testing.T) {
	codes := map[string]bool{"P-0401": true, "000001": true, "a": true, "": false, "-a": false, "a-": false, "a_b": false,
		"a b": false, "A1234567890123456789012345678901234567890": false, "A123456789012345678901234567890123456789": true}
	for c, ok := range codes {
		if (scheme.ValidateCode(c) == nil) != ok {
			t.Errorf("ValidateCode(%q) ok=%v", c, !ok)
		}
	}
	names := map[string]bool{"xxyy": true, "a-1": true, "": false, "Xxyy": false, "a_b": false,
		"abcdefghijklmnopqrstuvwxyz0123456": false, "abcdefghijklmnopqrstuvwxyz012345": true}
	for n, ok := range names {
		if (scheme.ValidateName(n) == nil) != ok {
			t.Errorf("ValidateName(%q) ok=%v", n, !ok)
		}
	}
}

type badScheme struct{ schemetest.Serial }

func (badScheme) Name() string { return "bad" }
func (badScheme) Init() (scheme.InitResult, error) {
	return scheme.InitResult{TopCode: "-oops"}, nil
}

type badName struct{ schemetest.Serial }

func (badName) Name() string { return "Bad_Name" }

func TestRegistry(t *testing.T) {
	r := scheme.Default()
	if got := r.Names(); !reflect.DeepEqual(got, []string{"xxyy"}) {
		t.Fatalf("%v", got)
	}
	if err := schemetest.Register(r); err != nil {
		t.Fatal(err)
	}
	if schemetest.Register(r) == nil {
		t.Fatal("duplicate must fail")
	}
	if r.Register(badName{}) == nil {
		t.Fatal("bad name must fail")
	}
	// no leakage into another registry
	if _, ok := scheme.Default().Get("serial"); ok {
		t.Fatal("leaked")
	}
	// output validation
	if err := r.Register(badScheme{}); err != nil {
		t.Fatal(err)
	}
	b, _ := r.Get("bad")
	if _, err := b.Init(); err == nil {
		t.Fatal("invalid code from Init must be rejected")
	}
	if _, ok := r.Get("nope"); ok {
		t.Fatal("unknown scheme")
	}
}

func TestSerialThroughInterface(t *testing.T) {
	r := scheme.NewRegistry()
	if err := schemetest.Register(r); err != nil {
		t.Fatal(err)
	}
	s, _ := r.Get("serial")
	init, _ := s.Init()
	top := scheme.Item{Type: scheme.Assembly, Code: init.TopCode, Data: init.TopData}
	a := alloc(t, s, init.State, top, scheme.Assembly)
	p := alloc(t, s, a.State, top, scheme.Part)
	if init.TopCode != "000000" || a.Code != "000001" || p.Code != "000002" {
		t.Fatalf("%s %s %s", init.TopCode, a.Code, p.Code)
	}
	if !s.CanReparent(scheme.Item{Type: scheme.Part}) || !s.CanReparent(scheme.Item{Type: scheme.Multibody}) {
		t.Fatal("parts can reparent")
	}
	if mb := alloc(t, s, p.State, top, scheme.Multibody); mb.Code != "000003" {
		t.Fatalf("multibody %s", mb.Code)
	}
	res, ok := s.Parse("000123")
	if !ok || res.TypeKnown || res.Code != "000123" {
		t.Fatalf("%+v", res)
	}
	if _, ok := s.Parse("P-0401"); ok {
		t.Fatal("must not parse")
	}
	_, err := s.Allocate(scheme.AllocateInput{State: scheme.Data{"next": int64(1000000)}, Parent: top, Type: scheme.Part})
	if !errors.Is(err, scheme.ErrExhausted) {
		t.Fatal(err)
	}
}
