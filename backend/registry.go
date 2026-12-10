package backend

import (
	"errors"
	"fmt"
)

type Backend interface {
	Name() string
	OwnsModel(model string) bool
}

// Registry runs a model on the first other backend that owns it, and on its fallback when none does; the fallback's OwnsModel is never asked.
type Registry struct {
	fallback Backend
	others   []Backend
}

func NewRegistry(fallback Backend, others ...Backend) (*Registry, error) {
	seen := map[string]bool{}
	for _, b := range append([]Backend{fallback}, others...) {
		switch {
		case b == nil:
			return nil, errors.New("backend: nil backend")
		case b.Name() == "":
			return nil, errors.New("backend: backend with no name")
		case seen[b.Name()]:
			return nil, fmt.Errorf("backend: two backends named %q", b.Name())
		}
		seen[b.Name()] = true
	}
	return &Registry{fallback: fallback, others: others}, nil
}

func (r *Registry) ForModel(model string) Backend {
	for _, b := range r.others {
		if b.OwnsModel(model) {
			return b
		}
	}
	return r.fallback
}

func (r *Registry) ForName(name string) (Backend, bool) {
	if r.fallback.Name() == name {
		return r.fallback, true
	}
	for _, b := range r.others {
		if b.Name() == name {
			return b, true
		}
	}
	return nil, false
}

func (r *Registry) Names() []string {
	names := []string{r.fallback.Name()}
	for _, b := range r.others {
		names = append(names, b.Name())
	}
	return names
}
