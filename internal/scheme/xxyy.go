package scheme

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
)

// XXYYName is the registered name of the xxyy scheme.
const XXYYName = "xxyy"

// xxyy data keys.
const (
	keyNextAssemblyNo = "nextAssemblyNo"
	keyAssemblyNo     = "assemblyNo"
	keyPartNo         = "partNo"
	keyNextPartNo     = "nextPartNo"
)

const xxyyMax = 99

var xxyyRe = regexp.MustCompile(`^([AaPpMm])-([0-9]{4})$`)

// XXYY implements the xxyy scheme: code "<T>-<XX><YY>", e.g. "P-0401" or
// "M-0402". Parts and multibody parts share one sequence per assembly.
type XXYY struct{}

func (XXYY) Name() string { return XXYYName }

func (XXYY) Init() (InitResult, error) {
	return InitResult{
		State:   Data{keyNextAssemblyNo: int64(1)},
		TopCode: xxyyCode(Assembly, 0, 0),
		TopData: Data{keyAssemblyNo: int64(0), keyPartNo: int64(0), keyNextPartNo: int64(1)},
	}, nil
}

func (XXYY) Allocate(in AllocateInput) (AllocateResult, error) {
	if in.Parent.Type != Assembly {
		return AllocateResult{}, errors.New("xxyy: parent must be an assembly")
	}
	switch in.Type {
	case Assembly:
		next, err := getInt(in.State, keyNextAssemblyNo)
		if err != nil {
			return AllocateResult{}, err
		}
		if next > xxyyMax {
			return AllocateResult{}, ErrExhausted
		}
		state := cloneData(in.State)
		state[keyNextAssemblyNo] = next + 1
		return AllocateResult{
			Code: xxyyCode(Assembly, next, 0),
			Data: Data{keyAssemblyNo: next, keyPartNo: int64(0), keyNextPartNo: int64(1)},
			// Parent is untouched, but return its data so the caller
			// can write it back unconditionally.
			State:      state,
			ParentData: cloneData(in.Parent.Data),
		}, nil
	case Part, Multibody:
		xx, err := getInt(in.Parent.Data, keyAssemblyNo)
		if err != nil {
			return AllocateResult{}, err
		}
		next, err := getInt(in.Parent.Data, keyNextPartNo)
		if err != nil {
			return AllocateResult{}, err
		}
		if next > xxyyMax {
			return AllocateResult{}, ErrExhausted
		}
		pd := cloneData(in.Parent.Data)
		pd[keyNextPartNo] = next + 1
		return AllocateResult{
			Code:       xxyyCode(in.Type, xx, next),
			Data:       Data{keyAssemblyNo: xx, keyPartNo: next},
			State:      cloneData(in.State),
			ParentData: pd,
		}, nil
	}
	return AllocateResult{}, fmt.Errorf("xxyy: invalid item type %q", in.Type)
}

func (XXYY) Parse(s string) (ParseResult, bool) {
	m := xxyyRe.FindStringSubmatch(s)
	if m == nil {
		return ParseResult{}, false
	}
	t := strings.ToUpper(m[1])
	typ := Part
	switch t {
	case "A":
		typ = Assembly
	case "M":
		typ = Multibody
	}
	return ParseResult{Type: typ, TypeKnown: true, Code: t + "-" + m[2]}, true
}

// CanReparent: assemblies can move; parts and multibody parts cannot (XX fixes
// the assembly).
func (XXYY) CanReparent(it Item) bool { return it.Type == Assembly }

// PublicData returns {assemblyNo, partNo} without counters.
func (XXYY) PublicData(d Data) Data {
	out := Data{}
	for _, k := range []string{keyAssemblyNo, keyPartNo} {
		if v, err := getInt(d, k); err == nil {
			out[k] = v
		}
	}
	return out
}

func xxyyCode(t ItemType, xx, yy int64) string {
	letter := "P"
	switch t {
	case Assembly:
		letter = "A"
	case Multibody:
		letter = "M"
	}
	return fmt.Sprintf("%s-%02d%02d", letter, xx, yy)
}

// getInt decodes a number that may come back from Mongo as int32, int64 or
// float64 (or a Go int when never persisted).
func getInt(d Data, key string) (int64, error) {
	v, ok := d[key]
	if !ok {
		return 0, fmt.Errorf("xxyy: missing %q", key)
	}
	switch n := v.(type) {
	case int:
		return int64(n), nil
	case int8:
		return int64(n), nil
	case int16:
		return int64(n), nil
	case int32:
		return int64(n), nil
	case int64:
		return n, nil
	case uint8:
		return int64(n), nil
	case uint16:
		return int64(n), nil
	case uint32:
		return int64(n), nil
	case float32:
		return floatInt(key, float64(n))
	case float64:
		return floatInt(key, n)
	}
	return 0, fmt.Errorf("xxyy: %q has unsupported type %T", key, v)
}

func floatInt(key string, f float64) (int64, error) {
	if f != math.Trunc(f) || math.Abs(f) > 1<<53 {
		return 0, fmt.Errorf("xxyy: %q is not an integer: %v", key, f)
	}
	return int64(f), nil
}
