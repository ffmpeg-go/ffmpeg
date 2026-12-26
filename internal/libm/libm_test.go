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

package libm

import (
	"math"
	"math/big"
	"math/rand/v2"
	"strconv"
	"testing"
)

// nearest returns the double-precision number that is nearest to the sum of a Taylor series.
//
// Parameters:
//   - x: the variable.
//   - first: the exponent of the first term.
//   - step: the difference between the exponents of two terms. The sign changes if the step is 2.
func nearest(x float64, first, step int) float64 {
	const precision = 2000
	number := func(v float64) *big.Float { return new(big.Float).SetPrec(precision).SetFloat64(v) }
	term, sum, variable := number(1), number(0), number(x)
	for n := 0; n < 400; n++ {
		if n > 0 {
			term.Mul(term, variable)
			term.Quo(term, number(float64(n)))
		}
		if n%step == first {
			if step == 2 && n/2%2 == 1 {
				sum.Sub(sum, term)
			} else {
				sum.Add(sum, term)
			}
		}
	}
	result, _ := sum.Float64()
	return result
}

// TestNearest compares the functions with numbers that have 2000 bits.
func TestNearest(t *testing.T) {
	for i := range 1500 {
		x := float64(i-750) * 0.0567891234
		if got, want := Sin(x), nearest(x, 1, 2); got != want {
			t.Errorf("Sin(%v) = %x, want %x", x, got, want)
		}
		if got, want := Cos(x), nearest(x, 0, 2); got != want {
			t.Errorf("Cos(%v) = %x, want %x", x, got, want)
		}
		if got, want := Exp(x), nearest(x, 0, 1); got != want {
			t.Errorf("Exp(%v) = %x, want %x", x, got, want)
		}
	}
}

// TestTableSine compares the fast version of the sine with the slow version. It also tests how often the fast version has a result.
func TestTableSine(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	for _, size := range []float64{1e-9, 1e-3, 0.1, 0.79, 2, 10, 1e3, 1e6, 1e8} {
		found, tests := 0, 40000
		for range tests {
			x, turns := (random.Float64()*2-1)*size, random.IntN(2)
			if x == 0 {
				continue
			}
			result, ok := tableSine(x, turns)
			if !ok {
				continue
			}
			found++
			a := quadrant(x, turns)
			if want := a.exact().high; result != want {
				t.Fatalf("the sine of %v with %d turns is %x, want %x", x, turns, result, want)
			}
		}
		t.Logf("%v: %d of %d results", size, found, tests)
		if size <= 1e5 && found < tests*8/10 {
			t.Errorf("the fast version has a result for only %d of %d angles below %v", found, tests, size)
		}
	}
}

// TestInverse compares the functions with others that have an exact relation to them.
func TestInverse(t *testing.T) {
	const precision = 300
	number := func(v float64) *big.Float { return new(big.Float).SetPrec(precision).SetFloat64(v) }
	// exponential returns e to the power x with many bits.
	exponential := func(x float64) *big.Float {
		sum, term := number(1), number(1)
		for n := 1; n < 200; n++ {
			sum.Add(sum, term.Quo(term.Mul(term, number(x)), number(float64(n))))
		}
		return sum
	}
	// exact returns the natural logarithm of x with many bits. It adds the first two terms of the series to an estimate.
	exact := func(x float64) *big.Float {
		estimate := math.Log(x)
		ratio := exponential(estimate)
		ratio.Quo(number(x), ratio).Sub(ratio, number(1))
		square := number(0).Mul(ratio, ratio)
		return ratio.Sub(ratio, square.Quo(square, number(2))).Add(ratio, number(estimate))
	}
	for i := range 1500 {
		x := math.Exp(float64(i-750)*0.0167891234 + 0.001)
		// The logarithm is correct if x is between the powers of the two middles to the next numbers.
		got := Log(x)
		for _, side := range []float64{math.Inf(-1), math.Inf(1)} {
			distance := (math.Nextafter(got, side) - got) / 2
			limit := exponential(got)
			limit.Mul(limit, exponential(distance))
			if limit.Cmp(number(x)) != int(math.Copysign(1, side)) {
				t.Errorf("Log(%v) = %x is not correct", x, got)
			}
		}

		binary := exact(x)
		if want, _ := binary.Quo(binary, exact(2)).Float64(); Log2(x) != want {
			t.Errorf("Log2(%v) = %x, want %x", x, Log2(x), want)
		}

		x = float64(i-750) * 0.0567891234
		positive, negative := exponential(x), exponential(-x)
		want, _ := positive.Quo(positive.Sub(positive, negative), number(2)).Float64()
		if got := Sinh(x); got != want {
			t.Errorf("Sinh(%v) = %x, want %x", x, got, want)
		}
		if got, want := Tan(x), math.Tan(x); math.Abs(got-want) > math.Abs(want)*0x1p-51 {
			t.Errorf("Tan(%v) = %x, want %x", x, got, want)
		}
		angle := math.Remainder(x, 2*math.Pi)
		if got := Atan2(Sin(angle), Cos(angle)); math.Abs(got-angle) > 0x1p-52 {
			t.Errorf("Atan2 = %v, want %v", got, angle)
		}
	}
	for i := range 100 {
		x, _ := strconv.ParseFloat("1e"+strconv.Itoa(i-50), 64)
		if got := Log10(x); got != float64(i-50) {
			t.Errorf("Log10(%v) = %v", x, got)
		}
		if got := Pow(10, float64(i-50)); got != x {
			t.Errorf("Pow(10, %v) = %v", i-50, got)
		}
		if got := Log2(math.Ldexp(1, i-50)); got != float64(i-50) {
			t.Errorf("Log2 = %v, want %v", got, i-50)
		}
		base, exponent := float64(i)*0.0371+0.01, float64(i-50)*0.0913
		if got, want := Pow64To32(base, exponent), float32(Pow(base, exponent)); got != want {
			t.Errorf("Pow64To32(%v, %v) = %v, want %v", base, exponent, got, want)
		}
	}
	if got := Hypot(3*0x1p700, -4*0x1p700); got != 5*0x1p700 {
		t.Errorf("Hypot = %v", got)
	}
	for x, want := range map[float64]float64{0: 1, 3: 8, -2: 0.25, 0.5: math.Sqrt2, 2000: math.Inf(1)} {
		if got := Exp2(x); got != want {
			t.Errorf("Exp2(%v) = %x, want %x", x, got, want)
		}
	}
}

// TestFastLog compares the fast function with the accurate one. It permits a different last bit in few results.
func TestFastLog(t *testing.T) {
	const count = 200000
	different := 0
	for i := range count {
		x := math.Exp(float64(i-count/2) * 0.0028567891234)
		if i&1 == 0 {
			x = 1 + float64(i-count/2)*1.23e-7
		}
		want := Log(x)
		if got := FastLog(x); got != want {
			different++
			if got != math.Nextafter(want, math.Inf(-1)) && got != math.Nextafter(want, math.Inf(1)) {
				t.Fatalf("FastLog(%v) = %x, want %x", x, got, want)
			}
		}
	}
	if different > count/50 {
		t.Errorf("%d of %d results are different", different, count)
	}
	for _, x := range []float64{0, 1, math.Inf(1), 0x1p-1060} {
		if got, want := FastLog(x), math.Log(x); got != want {
			t.Errorf("FastLog(%v) = %v, want %v", x, got, want)
		}
	}
}

// TestErf compares the function with the one of Go, which has the same algorithm.
func TestErf(t *testing.T) {
	for i := range 20000 {
		x := float64(i-10000) * 0.000712345
		if got, want := Erf(x), math.Erf(x); math.Abs(got-want) > math.Abs(want)*0x1p-52 {
			t.Fatalf("Erf(%v) = %x, want %x", x, got, want)
		}
	}
	if v := Erf(math.Inf(-1)); v != -1 {
		t.Errorf("Erf(-Inf) = %v", v)
	}
}

// TestHyperbolic compares the hyperbolic functions with the package math.
func TestHyperbolic(t *testing.T) {
	for i := range 20000 {
		x := float64(i-10000) * 0.0019345
		if got, want := Tanh(x), math.Tanh(x); math.Abs(got-want) > math.Abs(want)*0x1p-51 {
			t.Fatalf("Tanh(%v) = %x, want %x", x, got, want)
		}
		if got, want := Cosh(x), math.Cosh(x); math.Abs(got-want) > want*0x1p-51 {
			t.Fatalf("Cosh(%v) = %x, want %x", x, got, want)
		}
	}
}

// TestFast compares the fast functions with the accurate ones. Only a few results can have a different last bit.
func TestFast(t *testing.T) {
	cube := func(f func(x, y float64) float64) func(float64) float64 {
		return func(x float64) float64 { return f(math.Abs(x), 3) }
	}
	for name, f := range map[string]struct{ fast, accurate func(float64) float64 }{
		"FastAtan": {FastAtan, func(x float64) float64 { return Atan2(x, 1) }},
		"FastExp2": {FastExp2, Exp2},
		"FastLog2": {func(x float64) float64 { return FastLog2(math.Abs(x)) }, func(x float64) float64 { return Log2(math.Abs(x)) }},
		"FastPow":  {cube(FastPow), cube(Pow)},
	} {
		different := 0
		for i := range 40000 {
			x := float64(i-20000) * 0.0003123456789
			if got, want := f.fast(x), f.accurate(x); got != want {
				different++
				if math.Abs(got-want) > math.Abs(want)*0x1p-52 {
					t.Fatalf("%s(%v) = %x, want %x", name, x, got, want)
				}
			}
		}
		if different > 800 {
			t.Errorf("%s: %d results of 40000 are different", name, different)
		}
	}
}

// BenchmarkFastLog measures the fast function with different arguments.
func BenchmarkFastLog(b *testing.B) {
	x, sum := 1e-5, 0.
	for b.Loop() {
		sum += FastLog(x)
		x += 1e-5
	}
}

// TestNarrow compares the fast functions with the accurate ones.
func TestNarrow(t *testing.T) {
	for i := range 200000 {
		x := float64(i-100000) * 0.0008567891234
		if got, want := Cos64To32(x), float32(Cos(x)); got != want {
			t.Fatalf("Cos64To32(%v) = %x, want %x", x, got, want)
		}
		if got, want := Exp64To32(x), float32(Exp(x)); got != want {
			t.Fatalf("Exp64To32(%v) = %x, want %x", x, got, want)
		}
	}
	if v := Exp64To32(math.Inf(-1)); v != 0 {
		t.Errorf("Exp64To32(-Inf) = %v", v)
	}
}

// TestFastExp compares the fast function with the accurate one. It permits a different last bit in few results.
func TestFastExp(t *testing.T) {
	const count = 200000
	different := 0
	for i := range count {
		x := float64(i-count/2) * 0.0068567891234
		want := Exp(x)
		if got := FastExp(x); got != want {
			different++
			if got != math.Nextafter(want, 0) && got != math.Nextafter(want, math.Inf(1)) {
				t.Fatalf("FastExp(%v) = %x, want %x", x, got, want)
			}
		}
	}
	if different > count/50 {
		t.Errorf("%d of %d results are different", different, count)
	}
	for _, x := range []float64{math.Inf(-1), 0, 1000} {
		if got, want := FastExp(x), math.Exp(x); got != want {
			t.Errorf("FastExp(%v) = %v, want %v", x, got, want)
		}
	}
}

// BenchmarkFastExp measures the fast function with different arguments.
func BenchmarkFastExp(b *testing.B) {
	x, sum := -5., 0.
	for b.Loop() {
		sum += FastExp(x)
		x += 1e-5
	}
}

// TestSpecial checks numbers that are not usual.
func TestSpecial(t *testing.T) {
	if v := Sin(math.Copysign(0, -1)); v != 0 || !math.Signbit(v) {
		t.Errorf("Sin(-0) = %v", v)
	}
	for _, x := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		if v := Sin(x); !math.IsNaN(v) {
			t.Errorf("Sin(%v) = %v", x, v)
		}
	}
	if v := Exp(math.Inf(-1)); v != 0 {
		t.Errorf("Exp(-Inf) = %v", v)
	}
	if v := BesselI0(9); math.Abs(v/1093.5883545113747-1) > 1e-14 {
		t.Errorf("BesselI0(9) = %v", v)
	}
}

// TestQuick checks that the fast calculation gives the same results as the accurate series.
func TestQuick(t *testing.T) {
	slow := 0
	const count = 200000
	for i := range count {
		angle := float64(i-count/2) * (math.Pi / 4 / (count / 2))
		r := double{angle, angle * 0x1p-55}
		square := r.mul(r)
		square = double{-square.high, -square.low}
		for _, c := range []struct {
			first   double
			p       *taylor
			divisor int
		}{{r, &sineSeries, 2}, {double{1, 0}, &cosineSeries, 1}} {
			got, ok := quick(c.first, square, c.p)
			if want := series(c.first, square, c.divisor, 2).high; ok && got != want {
				t.Fatalf("%g: got %x, want %x", r.high, got, want)
			} else if !ok {
				slow++
			}
		}
	}
	if slow > count/10 {
		t.Errorf("%d of %d results are not fast", slow, 2*count)
	}
}

// BenchmarkSin measures one call.
func BenchmarkSin(b *testing.B) {
	for i := range b.N {
		Sin(float64(i&1023) * 0.1)
	}
}

// TestSinglePrecision compares the results with those of the GNU C Library, which gave the checksums.
func TestSinglePrecision(t *testing.T) {
	for _, tt := range []struct {
		name string
		f    func(float32) float32
		end  float64
		want uint32
	}{
		{"Sin32", Sin32, 1e9, 0x9684e5af},
		{"Cos32", Cos32, 1e9, 0xe610eae9},
		{"Cbrt32", Cbrt32, math.Inf(1), 0x050dd0c4},
		{"Atan32", Atan32, math.Inf(1), 0x2ffcfd5a},
		{"Log232", Log232, math.Inf(1), 0xa0e9b57c},
		{"Log32", Log32, math.Inf(1), 0x7a77ea6c},
		{"Log1032", Log1032, math.Inf(1), 0xceb1bccc},
		{"Exp232", Exp232, 150, 0xec3e3b29},
		{"Exp32", Exp32, 100, 0xc214ff4f},
		{"Tanh32", Tanh32, math.Inf(1), 0x91cd7e53},
		{"Sinh32", Sinh32, 80, 0xd66dd9db},
		{"Acos32", Acos32, 1, 0x9ba422e6},
		{"Asin32", Asin32, 1, 0xb6ccd37a},
		{"Asinh32", Asinh32, math.Inf(1), 0xdaceb24c},
		{"Tan32", Tan32, 100, 0xa8861cdf},
		{"Erf32", Erf32, math.Inf(1), 0xbabbd1f2},
		{"Pow32 base", func(x float32) float32 { return Pow32(x, 0.29) }, math.Inf(1), 0xdaf202cd},
		{"Pow32 exponent", func(x float32) float32 { return Pow32(1.37, x) }, 300, 0x7a0a3bbf},
	} {
		sum := uint32(0)
		for bits := uint32(0); bits < math.Float32bits(float32(tt.end)); bits += 10007 {
			sum = sum*31 + math.Float32bits(tt.f(math.Float32frombits(bits)))
		}
		if sum != tt.want {
			t.Errorf("%s: got the checksum %08x", tt.name, sum)
		}
	}

	sum, random := uint32(0), uint32(1)
	next := func() float32 { // The exponents are near 0.
		random = random*1664525 + 1013904223
		return math.Float32frombits(random&0x807fffff | (100+random>>23%50)<<23)
	}
	for range 200000 {
		y, x := next(), next()
		sum = sum*31 + math.Float32bits(Atan232(y, x))
	}
	if sum != 0x1ab60866 {
		t.Errorf("Atan232: got the checksum %08x", sum)
	}
	negativeZero := float32(math.Copysign(0, -1))
	for _, tt := range []struct{ y, x, want float32 }{{0, 0, 0}, {0, 1, 0}, {1, 0, math.Pi / 2}, {0, -1, math.Pi}, {negativeZero, -1, -math.Pi}, {0, negativeZero, math.Pi}, {-1, 0, -math.Pi / 2}, {-1, 1, -math.Pi / 4}} {
		if got := Atan232(tt.y, tt.x); got != tt.want {
			t.Errorf("Atan232(%v, %v) is %v, not %v", tt.y, tt.x, got, tt.want)
		}
	}
}
