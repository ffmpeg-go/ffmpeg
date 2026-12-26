package visual

import (
	"math/rand/v2"
	"slices"
	"testing"
)

// numbers returns random numbers.
//
// Parameters:
//   - n: the number of numbers.
//   - low, high: the limits.
func numbers(n int, low, high float32) []float32 {
	values := make([]float32, n)
	for i := range values {
		values[i] = low + rand.Float32()*(high-low)
	}
	return values
}

// TestToneKernels compares the versions of the functions for the filter showcqt.
func TestToneKernels(t *testing.T) {
	const n = 333
	colors, factors, offsets := numbers(n, -112, 112), numbers(n, 0, 1), numbers(n, 0, 128)
	want := make([]byte, n)
	mixRowPlain(want, colors, factors, offsets)
	for name, mix := range mixRow.All() {
		got := make([]byte, n)
		if mix(got, colors, factors, offsets); !slices.Equal(got, want) {
			t.Errorf("mixRow %s: the result is different", name)
		}
	}
	heights := numbers(n, 0, 1)
	inverses := make([]float32, n)
	for i, height := range heights {
		inverses[i] = 1 / (height + .0001)
	}
	for _, limit := range []float32{0, .4, 1} {
		want := make([]float32, n)
		barRowPlain(want, heights, inverses, .3, limit)
		for name, calculate := range barRow.All() {
			got := make([]float32, n)
			if calculate(got, heights, inverses, .3, limit); !slices.Equal(got, want) {
				t.Errorf("barRow %s: the result is different for the limit %g", name, limit)
			}
		}
	}
}
