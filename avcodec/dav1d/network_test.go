// dav1d, test for the steps of the inverse transforms
// Copyright © 2018-2019, VideoLAN and dav1d authors
// Copyright © 2018-2019, Two Orioles, LLC
// The file COPYING has the licence.

//go:build goexperiment.simd && (amd64 || arm64)

package dav1d

import (
	"math"
	"testing"
)

// TestNetworkRange examines the constant [largestRow]. Each value in a transform is a sum of the inputs with factors. If the largest
// factor is less than 2, the value is less than two times the sum of the absolute values of the inputs, thus it has 16 bits.
func TestNetworkRange(t *testing.T) {
	const size = 64
	for level, list := range networks {
		for kind := range list {
			n := list[kind][0]
			if n == nil {
				continue
			}
			var factors [size][size]float64 // The indexes are the slot and the input.
			for i, slot := range n.inputs[:n.size] {
				factors[slot][i] = 1
			}
			largest := 1.0
			// replace puts the factors of new values in two slots.
			replace := func(x, y uint8, xx, xy, yx, yy float64) {
				for i := range size {
					a, b := factors[x][i], factors[y][i]
					factors[x][i], factors[y][i] = a*xx+b*xy, a*yx+b*yy
					largest = max(largest, math.Abs(factors[x][i]), math.Abs(factors[y][i]))
				}
			}
			for _, s := range n.stages {
				for _, r := range s.rotations {
					factor := func(pair int32, shift int) float64 { return float64(int16(pair>>shift)) / 4096 }
					replace(r.x, r.y, factor(r.factors[0], 0), factor(r.factors[0], 16), factor(r.factors[1], 0), factor(r.factors[1], 16))
				}
				for _, b := range s.butterflies {
					replace(b.x, b.y, 1, 1, 1, -1)
				}
			}
			if limit := math.MaxInt16/float64(largestRow) - 0.01; largest > limit {
				t.Errorf("level %d, type %d: the largest factor is %f, not less than %f", level, kind, largest, limit)
			}
			t.Logf("level %d, type %d: the largest factor is %f", level, kind, largest)
		}
	}
}
