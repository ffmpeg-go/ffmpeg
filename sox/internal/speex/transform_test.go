// Tests for the transform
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

package speex

import (
	"fmt"
	"math"
	"math/rand/v2"
	"testing"
)

// TestTransform compares the transform with the definition, and transforms the spectrum back.
func TestTransform(t *testing.T) {
	for _, n := range []int{2, 3, 4, 5, 6, 8, 9, 14, 15, 16, 18, 22, 32, 36, 49, 60, 90, 126, 180, 256} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			random := rand.New(rand.NewPCG(1, 2))
			signal := make([]float32, n)
			for i := range signal {
				signal[i] = random.Float32() - .5
			}
			transform := newTransform(n)
			got := append([]float32(nil), signal...)
			transform.forward(got)
			for i, v := range got {
				var want float64
				for j, x := range signal {
					sin, cos := math.Sincos(2 * math.Pi * float64((i+1)/2*j%n) / float64(n))
					if i%2 == 1 {
						want += float64(x) * cos
					} else if i > 0 {
						want -= float64(x) * sin
					} else {
						want += float64(x)
					}
				}
				if math.Abs(float64(v)-want) > 1e-5 {
					t.Fatalf("value %d is %g, want %g", i, v, want)
				}
			}
			transform.backward(got)
			for i, v := range got {
				if math.Abs(float64(v/float32(n)-signal[i])) > 1e-6 {
					t.Fatalf("sample %d is %g, want %g", i, v/float32(n), signal[i])
				}
			}
		})
	}
}
