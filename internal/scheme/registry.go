package scheme

import (
	"fmt"
	"sort"
	"sync"
)

// Registry maps scheme names to implementations. Registered schemes are
// wrapped so that every code they output is validated (ValidateCode), so a
// buggy scheme cannot write a bad code.
//
// Registry is a value, not global state: Default returns a fresh registry
// containing only xxyy; tests call Register on their own copy to add an extra
// scheme without leaking into other tests.
type Registry struct {
	mu      sync.RWMutex
	schemes map[string]Scheme
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry { return &Registry{schemes: map[string]Scheme{}} }

// Default returns a new registry with xxyy registered.
func Default() *Registry {
	r := NewRegistry()
	if err := r.Register(XXYY{}); err != nil {
		panic(err)
	}
	return r
}

// Register adds a scheme. It fails on an invalid or duplicate name.
func (r *Registry) Register(s Scheme) error {
	if err := ValidateName(s.Name()); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.schemes[s.Name()]; dup {
		return fmt.Errorf("scheme: %q already registered", s.Name())
	}
	r.schemes[s.Name()] = validated{s}
	return nil
}

// Get returns the scheme registered under name.
func (r *Registry) Get(name string) (Scheme, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	s, ok := r.schemes[name]
	return s, ok
}

// Names lists the registered names, sorted.
func (r *Registry) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.schemes))
	for n := range r.schemes {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// validated enforces output rules on any scheme.
type validated struct{ Scheme }

func (v validated) Init() (InitResult, error) {
	res, err := v.Scheme.Init()
	if err != nil {
		return res, err
	}
	if err := ValidateCode(res.TopCode); err != nil {
		return InitResult{}, err
	}
	return res, nil
}

func (v validated) Allocate(in AllocateInput) (AllocateResult, error) {
	res, err := v.Scheme.Allocate(in)
	if err != nil {
		return AllocateResult{}, err
	}
	if err := ValidateCode(res.Code); err != nil {
		return AllocateResult{}, err
	}
	return res, nil
}

func (v validated) Parse(s string) (ParseResult, bool) {
	res, ok := v.Scheme.Parse(s)
	if !ok {
		return ParseResult{}, false
	}
	if ValidateCode(res.Code) != nil {
		return ParseResult{}, false
	}
	return res, true
}
