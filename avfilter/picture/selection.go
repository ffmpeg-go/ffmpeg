// selection of values by their rank
//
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

package picture

import (
	"math/bits"

	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

// The functions that sort two rows have versions with vectors.
var (
	sortBytes = kernel.New(sortPairs[uint8])
	sortWords = kernel.New(sortPairs[uint16])
)

// sortPairs sorts pairs of values.
//
// Parameters:
//   - low, high: receive the smaller and the larger value of each pair. They can use the same memory as the inputs.
//   - a, b: the values. All slices have the same length.
func sortPairs[T uint8 | uint16](low, high, a, b []T) {
	a, b, high = a[:len(low)], b[:len(low)], high[:len(low)]
	for i, v := range a {
		w := b[i]
		low[i], high[i] = min(v, w), max(v, w)
	}
}

// rankSelection finds the values with some ranks at each position of several rows. It uses a sorting network: a fixed list of
// comparisons, which operate on full rows. Thus vectors calculate many positions at the same time.
type rankSelection[T uint8 | uint16] struct {
	sort   func(low, high, a, b []T)
	steps  [][2]int // The indexes of the rows for each comparison.
	rows   [][]T    // The rows during the calculation.
	buffer [][]T
}

// newRankSelection makes the list of comparisons.
//
// Parameters:
//   - sort: refer to [sortPairs].
//   - count: the number of rows.
//   - width: the largest number of values in a row.
//   - ranks: the necessary ranks. The smallest value has the rank 0.
func newRankSelection[T uint8 | uint16](sort func(low, high, a, b []T), count, width int, ranks ...int) *rankSelection[T] {
	s := &rankSelection[T]{sort: sort, rows: make([][]T, count), buffer: make([][]T, count)}
	for i := range s.buffer {
		s.buffer[i] = make([]T, width)
	}

	// This is the merge exchange sort of Batcher, algorithm 5.2.2M in The Art of Computer Programming.
	first := 1 << bits.Len(uint(count-1)) >> 1
	for p := first; p > 0; p /= 2 {
		remainder, distance := 0, p
		for q := first; ; q /= 2 {
			for i := range count - distance {
				if i&p == remainder {
					s.steps = append(s.steps, [2]int{i, i + distance})
				}
			}
			if q == p {
				break
			}
			remainder, distance = p, q-p
		}
	}

	// Remove the comparisons that have no effect on the necessary ranks.
	needed := make([]bool, count)
	for _, rank := range ranks {
		needed[rank] = true
	}
	kept := len(s.steps)
	for i := len(s.steps) - 1; i >= 0; i-- {
		if step := s.steps[i]; needed[step[0]] || needed[step[1]] {
			needed[step[0]], needed[step[1]] = true, true
			kept--
			s.steps[kept] = step
		}
	}
	s.steps = s.steps[kept:]
	return s
}

// find sorts the values at each position. In the result, the index of a row is the rank of its values. Only the necessary ranks
// are correct. The result is valid until the next call.
//
// Parameters:
//   - rows: the rows. The function does not change them.
func (s *rankSelection[T]) find(rows [][]T) [][]T {
	copy(s.rows, rows)
	for _, step := range s.steps {
		i, j := step[0], step[1]
		low, high := s.buffer[i][:len(rows[0])], s.buffer[j][:len(rows[0])]
		s.sort(low, high, s.rows[i], s.rows[j])
		s.rows[i], s.rows[j] = low, high
	}
	return s.rows
}
