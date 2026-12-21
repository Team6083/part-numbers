// Package schemetest provides a numbering scheme that exists only for tests
// (spec section 8, "編號模式"): a six-digit serial counter shared by
// assemblies and parts, where parts can change parent and the code does not
// encode the item type. It proves the scheme interface needs no changes in
// common code to support a different format.
package schemetest

import (
	"errors"
	"fmt"
	"regexp"

	"github.com/team6083/part-numbers/internal/scheme"
)

// Name is the registered name of the serial scheme.
const Name = "serial"

const max = 999999

var re = regexp.MustCompile(`^[0-9]{6}$`)

// Serial implements scheme.Scheme.
type Serial struct{}

// Register adds the serial scheme to r.
func Register(r *scheme.Registry) error { return r.Register(Serial{}) }

func (Serial) Name() string { return Name }

func (Serial) Init() (scheme.InitResult, error) {
	return scheme.InitResult{
		State:   scheme.Data{"next": int64(1)},
		TopCode: "000000",
		TopData: scheme.Data{"serial": int64(0)},
	}, nil
}

func (Serial) Allocate(in scheme.AllocateInput) (scheme.AllocateResult, error) {
	if in.Parent.Type != scheme.Assembly {
		return scheme.AllocateResult{}, errors.New("serial: parent must be an assembly")
	}
	next, err := toInt(in.State["next"])
	if err != nil {
		return scheme.AllocateResult{}, err
	}
	if next > max {
		return scheme.AllocateResult{}, scheme.ErrExhausted
	}
	state := scheme.Data{}
	for k, v := range in.State {
		state[k] = v
	}
	state["next"] = next + 1
	parent := scheme.Data{}
	for k, v := range in.Parent.Data {
		parent[k] = v
	}
	return scheme.AllocateResult{
		Code:       fmt.Sprintf("%06d", next),
		Data:       scheme.Data{"serial": next},
		State:      state,
		ParentData: parent,
	}, nil
}

func (Serial) Parse(s string) (scheme.ParseResult, bool) {
	if !re.MatchString(s) {
		return scheme.ParseResult{}, false
	}
	return scheme.ParseResult{Code: s}, true // type not encoded
}

func (Serial) CanReparent(scheme.Item) bool { return true }

func (Serial) PublicData(d scheme.Data) scheme.Data {
	out := scheme.Data{}
	if v, ok := d["serial"]; ok {
		out["serial"] = v
	}
	return out
}

func toInt(v any) (int64, error) {
	switch n := v.(type) {
	case int:
		return int64(n), nil
	case int32:
		return int64(n), nil
	case int64:
		return n, nil
	case float64:
		return int64(n), nil
	}
	return 0, fmt.Errorf("serial: bad counter %v (%T)", v, v)
}
