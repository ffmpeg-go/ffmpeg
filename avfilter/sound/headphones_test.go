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

package sound

import (
	"math/rand/v2"
	"slices"
	"testing"
)

// TestEarwaxKernels compares the versions of the filter earwax with the plain version.
func TestEarwaxKernels(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	for _, limit := range []int{1000, 65536} { // The large samples test the limits of the output.
		near, far := make([]int16, 100+earwaxSize), make([]int16, 100+earwaxSize)
		for i := range near {
			near[i], far[i] = int16(random.IntN(limit)-limit/2), int16(random.IntN(limit)-limit/2)
		}
		want := make([]int16, 100)
		earwaxRowPlain(want, near, far)
		for name, f := range earwaxRow.All() {
			got := make([]int16, 100)
			if f(got, near, far); !slices.Equal(got, want) {
				t.Errorf("%s: the samples are different", name)
			}
		}
	}
}
