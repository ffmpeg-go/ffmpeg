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

package avsort

import (
	"cmp"
	"slices"
	"testing"
)

// element is an element with a key and its first position.
type element struct{ key, position int }

// TestQuick compares the order of equal elements with FFmpeg.
func TestQuick(t *testing.T) {
	seed := uint32(1)
	for _, want := range [][]int{
		{0, 1},
		{2, 1, 0},
		{5, 1, 0, 4, 3, 2, 6},
		{11, 3, 5, 1, 12, 13, 19, 15, 10, 18, 14, 7, 0, 6, 8, 17, 4, 16, 2, 9},
		{0, 20, 33, 13, 38, 46, 47, 42, 11, 24, 4, 17, 23, 45, 14, 41, 2, 5, 25, 26, 36, 32, 22, 10, 18, 7, 1, 48, 8, 15, 6, 37, 28, 16, 27, 19, 39, 44, 29, 34, 31, 21, 12, 9, 35, 30, 3, 43, 40, 49},
	} {
		s := make([]element, len(want))
		for i := range s {
			seed = seed*1664525 + 1013904223
			s[i] = element{int(seed>>8) % 6, i}
		}
		Quick(s, func(a, b element) int { return cmp.Compare(a.key, b.key) })
		got := make([]int, len(s))
		for i, e := range s {
			got[i] = e.position
		}
		if !slices.Equal(got, want) {
			t.Errorf("the order is %v, not %v", got, want)
		}
	}
}
