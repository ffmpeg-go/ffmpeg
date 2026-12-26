// The window functions for transforms and filters.
// Copyright (c) 2015 Paul B Mahol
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

// Ported to Go from libavfilter/window_func.h in FFmpeg 9.1.

// Package window has the window functions for transforms and filters.
package window

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// Function is a window function. The filters accept these numbers in their options.
type Function int

const (
	Rectangle Function = iota
	Hann
	Hamming
	Blackman
	Bartlett
	Welch
	FlatTop
	BlackmanHarris
	BlackmanNuttall
	Sine
	Nuttall
	BartlettHann
	Lanczos
	Gauss
	Tukey
	Dolph // Dolph-Chebyshev.
	Cauchy
	Parzen
	Poisson
	Bohman
	Kaiser
)

// Names has the names that the options of filters accept.
var Names = map[string]int{
	"rect": int(Rectangle), "bartlett": int(Bartlett), "hann": int(Hann), "hanning": int(Hann), "hamming": int(Hamming),
	"blackman": int(Blackman), "welch": int(Welch), "flattop": int(FlatTop), "bharris": int(BlackmanHarris),
	"bnuttall": int(BlackmanNuttall), "bhann": int(BartlettHann), "sine": int(Sine), "nuttall": int(Nuttall), "lanczos": int(Lanczos),
	"gauss": int(Gauss), "tukey": int(Tukey), "dolph": int(Dolph), "cauchy": int(Cauchy), "parzen": int(Parzen),
	"poisson": int(Poisson), "bohman": int(Bohman), "kaiser": int(Kaiser),
}

// cosines has the coefficients of the functions that are a sum of cosines.
var cosines = map[Function][]float64{
	Hamming:         {.54, -.46},
	Blackman:        {.42659, -.49656, .076849},
	BlackmanHarris:  {.35875, -.48829, .14128, -.01168},
	BlackmanNuttall: {.3635819, -.4891775, .1365995, -.0106411},
	Nuttall:         {.355768, -.487396, .144232, -.012604},
	FlatTop: {
		1, -1.985844164102, 1.791176438506, -1.282075284005, .667777530266, -.240160796576, .056656381764, -.008134974479,
		.000624544650, -.000019808998, .000000132974,
	},
}

// overlaps has the recommended overlap for each function.
var overlaps = map[Function]float32{
	Bartlett: .5, Hann: .5, Hamming: .5, Blackman: .661, Welch: .293, FlatTop: .841, BlackmanHarris: .661, BlackmanNuttall: .661,
	BartlettHann: .5, Sine: .75, Nuttall: .663, Lanczos: .75, Gauss: .75, Tukey: .33, Dolph: .5, Cauchy: .75, Parzen: .75,
	Poisson: .75, Bohman: .75, Kaiser: .75,
}

// Overlap returns the recommended overlap between two windows, from 0 to 1.
func (f Function) Overlap() float32 { return overlaps[f] }

// New returns the values of a window function.
//
// Parameters:
//   - f: the function.
//   - size: the number of values.
func New(f Function, size int) []float32 {
	values := make([]float32, size)
	if f == Dolph {
		dolph(values)
		return values
	}
	at := cosineSum(cosines[f])
	if cosines[f] == nil {
		at = functions[f]
	}
	for i := range values {
		values[i] = float32(at(float64(i), float64(size-1)))
	}
	return values
}

// cosineSum returns a window function.
//
// Parameters:
//   - coefficients: the factors of the cosines.
func cosineSum(coefficients []float64) func(i, last float64) float64 {
	return func(i, last float64) float64 {
		sum := coefficients[0]
		for k, c := range coefficients[1:] {
			sum += float64(c * libm.Cos(float64(float64(2*(k+1))*math.Pi*i)/last))
		}
		return sum
	}
}

// functions has the other functions. The parameters are the index of a value and the index of the last value.
var functions = map[Function]func(i, last float64) float64{
	Rectangle: func(_, _ float64) float64 { return 1 },
	Hann:      func(i, last float64) float64 { return 0.5 * (1 - libm.Cos(float64(2*math.Pi*i)/last)) },
	Bartlett:  func(i, last float64) float64 { return 1 - math.Abs((i-float64(last/2))/(last/2)) },
	Welch: func(i, last float64) float64 {
		x := i - float64(last/2)
		return 1 - float64(x/(last/2)*x)/(last/2)
	},
	BartlettHann: func(i, last float64) float64 {
		return 0.62 - float64(0.48*math.Abs(i/last-0.5)) - float64(0.38*libm.Cos(float64(2*math.Pi*i)/last))
	},
	Sine: func(i, last float64) float64 { return libm.Sin(float64(math.Pi*i) / last) },
	Lanczos: func(i, last float64) float64 {
		x := 2*i/last - 1
		if x == 0 {
			return 1
		}
		return libm.Sin(float64(math.Pi*x)) / (math.Pi * x)
	},
	Gauss: func(i, last float64) float64 {
		x := (i - math.Trunc(last/2)) / (0.4 * last / 2)
		return libm.Exp(-0.5 * float64(x*x))
	},
	Tukey: func(i, last float64) float64 {
		middle := float64(float32(last / 2))
		distance := math.Abs(float64(float32(i - middle)))
		if distance < 0.3*middle {
			return 1
		}
		return 0.5 * (1 + libm.Cos(float64(math.Pi*(distance-float64(0.3*middle)))/(0.7*middle)))
	},
	Cauchy: func(i, last float64) float64 {
		x := 2 * (i/last - 0.5)
		if x <= -0.5 || x >= 0.5 {
			return 0
		}
		return 1 / (1 + float64(64*x*x))
	},
	Parzen: func(i, last float64) float64 {
		x := math.Abs(2 * (i/last - 0.5))
		switch {
		case x > 0.5:
			return 0
		case x > 0.25:
			return float64(2 * libm.Pow32(float32(1-2*x), 3))
		}
		return 1 - float64(24*x*x) + float64(48*x*x*x)
	},
	Poisson: func(i, last float64) float64 {
		x := math.Abs(2 * (i/last - 0.5))
		if x > 0.5 {
			return 0
		}
		return libm.Exp(-6 * x)
	},
	Bohman: func(i, last float64) float64 {
		x := math.Abs(2*(i/last) - 1)
		angle := float64(math.Pi * x)
		return float64((1-x)*libm.Cos(angle)) + float64(1/math.Pi*libm.Sin(angle))
	},
	Kaiser: func(i, last float64) float64 {
		x := float64(i*(2/last)) - 1
		return libm.BesselI0(12*math.Sqrt(1-float64(x*x))) * (1 / libm.BesselI0(12))
	},
}

// dolph calculates the Dolph-Chebyshev window.
//
// Parameters:
//   - values: receives the values.
func dolph(values []float32) {
	size, norm := len(values), 0.
	width := libm.Cosh(7.6009022095419887 / float64(size-1))
	c := 1 - 1/float64(width*width)
	for n := (size - 1) / 2; n >= 0; n-- {
		sum, before, term := 0., 1., 1.
		if n == 0 {
			sum = 1
		}
		for j := 1; j <= n && sum != before; j++ {
			before = sum
			term *= float64(float64(c*float64(size-n-j)) * (1 / float64(j)))
			sum = float64(term) + sum
			term *= float64(float64(n-j) * (1 / float64(j)))
		}
		sum /= float64(size - 1 - n)
		if norm == 0 {
			norm = sum
		}
		sum /= norm
		values[n], values[size-1-n] = float32(sum), float32(sum)
	}
}
