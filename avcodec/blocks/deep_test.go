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
package blocks

import (
	"math"
	"math/rand/v2"
	"testing"
)

// TestDeep compares the transforms for samples with more than 8 bits with the definition of the inverse cosine transform.
func TestDeep(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for _, transform := range []*DeepTransform{&Deep10, &Deep12} {
		largest := 1<<transform.depth - 1
		for range 200 {
			var b Block
			b[0] = int16(4 << transform.depth)
			for range r.IntN(12) {
				b[r.IntN(64)] += int16(r.IntN(1001) - 500)
			}
			var got [64]uint16
			in := b
			transform.Write(got[:], 8, &b)
			for i, v := range got {
				sum := 0.0
				for j, c := range in {
					// factor is the value of one cosine wave at one sample.
					factor := func(wave, sample int) float64 {
						if wave == 0 {
							return math.Sqrt(1.0 / 8)
						}
						return math.Cos(float64((2*sample+1)*wave)*math.Pi/16) / 2
					}
					sum += float64(c) * factor(j/8, i/8) * factor(j%8, i%8)
				}
				want := min(max(sum, 0), float64(largest))
				if math.Abs(float64(v)-want) > 1.5 {
					t.Fatalf("%d bits: sample %d is %d and not %.2f for the coefficients %v", transform.depth, i, v, want, in)
				}
			}
		}
	}
}

// TestWriteMean compares the short method with the complete transform.
func TestWriteMean(t *testing.T) {
	for mean := -3000; mean < 3000; mean++ {
		var got, want [64]byte
		b := Block{int16(mean)}
		WriteMean(got[:], 8, b[0])
		inverseDCT(&b)
		writePixels(want[:], 8, &b)
		if got != want {
			t.Fatalf("mean %d: got %d and not %d", mean, got[0], want[0])
		}
	}
}

// BenchmarkDeep measures the speed of a transform.
func BenchmarkDeep(b *testing.B) {
	var dst [64]uint16
	in := Block{8000, 40, -30, 20, 10, 0, 5, 8: 100, 9: -20}
	b.SetBytes(int64(len(dst) * 2))
	for b.Loop() {
		block := in
		Deep10.Write(dst[:], 8, &block)
	}
}
