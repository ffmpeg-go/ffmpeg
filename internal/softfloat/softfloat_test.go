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

package softfloat

import (
	"math"
	"math/rand/v2"
	"testing"
)

// value converts a number for a comparison.
func value(a Number) float64 { return math.Ldexp(float64(a.Mantissa), int(a.Exponent)-mantissaBits-1) }

// TestArithmetic compares the operations with floating-point numbers.
func TestArithmetic(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	random := func() Number {
		bits := r.IntN(30)
		return FromFixed(int32(r.Uint32())>>r.IntN(30)|1, bits)
	}
	for range 100000 {
		a, b := random(), random()
		x, y := value(a), value(b)
		largest := max(math.Abs(x), math.Abs(y))
		for _, tt := range []struct {
			name            string
			got             Number
			want, tolerance float64
		}{
			{"a*b", a.Mul(b), x * y, math.Abs(x * y)},
			{"a+b", a.Add(b), x + y, largest},
			{"a-b", a.Sub(b), x - y, largest},
		} {
			if got := value(tt.got); math.Abs(got-tt.want) > tt.tolerance*1e-8 {
				t.Fatalf("a=%g, b=%g: %s is %g, want %g", x, y, tt.name, got, tt.want)
			}
		}
		if math.Abs(x-y) > largest*1e-8 && a.Greater(b) != (x > y) {
			t.Fatalf("a=%g, b=%g: a > b is %t", x, y, a.Greater(b))
		}
	}
}

// TestLimits examines special values.
func TestLimits(t *testing.T) {
	third := One.Div(FromFixed(3, 0))
	if got := third.Fixed(20); got != 1<<20/3 {
		t.Errorf("1/3 is %d", got)
	}
	for _, v := range []int32{0, 1, -1, 1 << 29, math.MaxInt32 &^ 1, math.MinInt32} {
		if got := FromFixed(v, 0).Fixed(0); got != v {
			t.Errorf("%d becomes %d", v, got)
		}
	}
	if small := (Number{1 << 29, lowestExponent}); small.Mul(small) != Zero {
		t.Errorf("the product of small numbers is %v", small.Mul(small))
	}
}
