// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or
// modify it under the terms of the GNU Lesser General Public
// License as published by the Free Software Foundation; either
// version 2.1 of the License, or (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the GNU
// Lesser General Public License for more details.

// Package registry holds lists of components.
//
// A component adds itself from an init function. Thus a program contains only the components that it imports.
package registry

import (
	"fmt"
	"iter"
	"slices"
	"strings"
)

// Registry is a list of components of one type. T is the descriptor of a component.
//
// Fill a registry only from init functions. After that, it is safe for concurrent use.
type Registry[T any] struct {
	components map[string]*T
	names      []string // The names in their order.
}

// Add puts a component in the registry. It panics if the name is already there.
//
// Parameters:
//   - name: the name of the component in FFmpeg.
//   - component: the descriptor.
func (r *Registry[T]) Add(name string, component *T) {
	if r.components == nil {
		r.components = map[string]*T{}
	}
	if r.components[name] != nil {
		panic(fmt.Sprintf("registry: %q is already registered", name))
	}
	r.components[name] = component
	at, _ := slices.BinarySearch(r.names, name)
	r.names = slices.Insert(r.names, at, name)
}

// Get returns the component with a name, or nil. Some components have several names with commas between them, such as
// "matroska,webm". It is possible to use each of these names.
//
// Parameters:
//   - name: the name.
func (r *Registry[T]) Get(name string) *T {
	if component := r.components[name]; component != nil || name == "" {
		return component
	}
	for _, names := range r.names {
		if slices.Contains(strings.Split(names, ","), name) {
			return r.components[names]
		}
	}
	return nil
}

// All returns the components in the order of their names.
func (r *Registry[T]) All() iter.Seq[*T] {
	return func(yield func(*T) bool) {
		for _, name := range r.names {
			if !yield(r.components[name]) {
				return
			}
		}
	}
}
