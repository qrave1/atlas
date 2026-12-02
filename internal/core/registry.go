package core

import (
	"context"
	"github.com/qrave1/atlas/internal/model"
)

type Handler func(context.Context, string) (model.Reply, error)
type Module interface{ Register(*Registry) }
type Registry struct{ handlers map[string]Handler }

func New(modules ...Module) *Registry {
	r := &Registry{handlers: make(map[string]Handler)}
	for _, m := range modules {
		m.Register(r)
	}
	return r
}
func (r *Registry) Register(name string, h Handler) {
	if name == "" || h == nil || r.handlers[name] != nil {
		panic("invalid or duplicate route: " + name)
	}
	r.handlers[name] = h
}
func (r *Registry) Lookup(name string) Handler { return r.handlers[name] }
