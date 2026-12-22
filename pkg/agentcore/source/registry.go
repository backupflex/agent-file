package source

import "fmt"

// Registry resolves Source implementations by type.
//
// Registration seam for the job runner (t5): construct once with the
// available sources, e.g. NewRegistry(NewFileSource()), and look up
// by cfg.Source.Type at run time.
type Registry struct {
	byType map[string]Source
}

// NewRegistry builds a Registry from the given sources. It panics on
// a nil or duplicate source: wiring mistakes must fail at startup,
// not at first backup. (The constructor has no error return so fx
// providers can use it directly.)
func NewRegistry(sources ...Source) *Registry {
	r := &Registry{byType: make(map[string]Source, len(sources))}
	for _, s := range sources {
		if err := r.Register(s); err != nil {
			panic(fmt.Sprintf("source registry: %v", err))
		}
	}

	return r
}

// Register adds a Source to the registry.
func (r *Registry) Register(s Source) error {
	if s == nil {
		return fmt.Errorf("%w: nil source", ErrInvalidConfig)
	}
	if s.Type() == "" {
		return fmt.Errorf("%w: source type is empty", ErrInvalidConfig)
	}
	if _, ok := r.byType[s.Type()]; ok {
		return fmt.Errorf("%w: type %q", ErrDuplicateSource, s.Type())
	}

	r.byType[s.Type()] = s

	return nil
}

// Get returns the Source registered for typ.
func (r *Registry) Get(typ string) (Source, error) {
	s, ok := r.byType[typ]
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrUnknownSource, typ)
	}

	return s, nil
}
