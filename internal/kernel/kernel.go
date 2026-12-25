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

// Package kernel selects the fastest available version of a hot function.
//
// A kernel table is the only place where an accelerated version connects to a codec.
// Each table starts with a plain Go function, which is the reference for the other versions.
package kernel

import "iter"

// Table holds the versions of one hot function. F is the function type.
//
// Fill a table only from init functions. After that, a table is safe for concurrent use.
type Table[F any] struct {
	// Best is the version that callers use.
	Best F

	variants []variant[F]
}

// variant is one named version of a hot function.
type variant[F any] struct {
	name string
	fn   F
}

// New makes a table that contains only the plain Go version.
//
// Parameters:
//   - plain: the reference version. It must operate on each CPU.
func New[F any](plain F) *Table[F] {
	return &Table[F]{Best: plain, variants: []variant[F]{{"plain", plain}}}
}

// Add puts an accelerated version in the table and makes it the best one.
// Add versions in order of speed, with the fastest version last.
//
// Parameters:
//   - name: the name of the version in test and benchmark output.
//   - fn: the accelerated version. It must give the same output as the plain version, or as the assembly code
//     of FFmpeg if the two are different.
//   - supported: false if this CPU cannot run fn. Add then ignores the version.
func (t *Table[F]) Add(name string, fn F, supported bool) {
	if !supported {
		return
	}
	t.variants = append(t.variants, variant[F]{name, fn})
	t.Best = fn
}

// All returns the name and function of each version that this CPU supports. The plain version is first.
// Tests and benchmarks use it to compare all versions.
func (t *Table[F]) All() iter.Seq2[string, F] {
	return func(yield func(string, F) bool) {
		for _, v := range t.variants {
			if !yield(v.name, v.fn) {
				return
			}
		}
	}
}
