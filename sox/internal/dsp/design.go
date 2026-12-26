// libSoX internal DSP functions.
//
// Copyright (c) 2008,2012 robs@users.sourceforge.net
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

// Ported to Go from src/effects_i_dsp.c in sox_ng 14.9.0.1.

// Package dsp has the filters and the transforms that some effects of SoX share.
package dsp

import (
	"math"
	"slices"
	"sort"
)

// BesselI0 calculates the modified Bessel function of order zero.
//
// Parameters:
//   - x: the argument.
func BesselI0(x float64) float64 {
	term, sum, last := 1., 1., 0.
	x /= 2
	for i := 1.; sum != last; i++ {
		y := x / i
		last = sum
		term *= y * y
		sum += float64(term)
	}
	return sum
}

// Window multiplies filter coefficients by a sum of cosines.
//
// Parameters:
//   - h: the coefficients.
//   - terms: the level of each cosine, from the constant part to the highest frequency.
func Window(h []float64, terms ...float64) {
	for i := range h {
		x := 2 * math.Pi * float64(i) / float64(len(h)-1)
		sum := terms[0]
		for n, level := range terms[1:] {
			sum += float64(level * math.Cos(float64(n+1)*x))
		}
		h[i] *= sum
	}
}

// Hann multiplies filter coefficients by a Hann window.
//
// Parameters:
//   - h: the coefficients.
func Hann(h []float64) { Window(h, .5, -.5) }

// Blackman multiplies filter coefficients by a Blackman window.
//
// Parameters:
//   - h: the coefficients.
//   - alpha: the form of the window, usually 0.16.
func Blackman(h []float64, alpha float64) { Window(h, (1-alpha)*.5, -.5, alpha*.5) }

// Hamming multiplies filter coefficients by a Hamming window.
//
// Parameters:
//   - h: the coefficients.
func Hamming(h []float64) { Window(h, .53836, -.46164) }

// Bartlett multiplies filter coefficients by a window with the form of a triangle.
//
// Parameters:
//   - h: the coefficients.
func Bartlett(h []float64) {
	half := float64(float64(len(h)-1) / 2)
	for i := range h {
		h[i] *= float64(1 / half * (half - math.Abs(float64(i)-half)))
	}
}

// Dolph multiplies filter coefficients by a Dolph-Chebyshev window.
//
// Parameters:
//   - h: the coefficients.
//   - attenuation: the attenuation of the side lobes in dB.
func Dolph(h []float64, attenuation float64) {
	n := len(h)
	b := math.Cosh(math.Acosh(math.Pow(10, attenuation/20)) / float64(n-1))
	c := 1 - 1/float64(b*b)
	norm := 0.
	for i := (n - 1) / 2; i >= 0; i-- { // From the center to the ends.
		sum, last, term := 0., 1., 1.
		if i == 0 {
			sum = 1
		}
		for j := 1; j <= i && sum != last; j++ {
			last = sum
			term = float64(term * float64(c*float64(n-i-j)*(1/float64(j))))
			sum += term
			term = float64(term * float64(float64(i-j)*(1/float64(j))))
		}
		sum /= float64(n - 1 - i)
		if norm == 0 {
			norm = sum
		}
		h[i] *= sum / norm
		h[n-1-i] *= sum / norm
	}
}

// Kaiser multiplies filter coefficients by a Kaiser window.
//
// Parameters:
//   - h: the coefficients.
//   - beta: the form of the window.
func Kaiser(h []float64, beta float64) {
	for i := range h {
		x := float64(2*float64(i)/float64(len(h)-1)) - 1
		h[i] *= BesselI0(beta*math.Sqrt(1-float64(x*x))) / BesselI0(beta)
	}
}

// kaiserCoefficients has the polynomials for KaiserBeta. The width of the transition doubles from one line to the next.
var kaiserCoefficients = [...][4]float64{
	{-6.784957e-10, 1.02856e-05, 0.1087556, -0.8988365 + .001},
	{-6.897885e-10, 1.027433e-05, 0.10876, -0.8994658 + .002},
	{-1.000683e-09, 1.030092e-05, 0.1087677, -0.9007898 + .003},
	{-3.654474e-10, 1.040631e-05, 0.1087085, -0.8977766 + .006},
	{8.106988e-09, 6.983091e-06, 0.1091387, -0.9172048 + .015},
	{9.519571e-09, 7.272678e-06, 0.1090068, -0.9140768 + .025},
	{-5.626821e-09, 1.342186e-05, 0.1083999, -0.9065452 + .05},
	{-9.965946e-08, 5.073548e-05, 0.1040967, -0.7672778 + .085},
	{1.604808e-07, -5.856462e-05, 0.1185998, -1.34824 + .1},
	{-1.511964e-07, 6.363034e-05, 0.1064627, -0.9876665 + .18},
}

// polynomial calculates a polynomial.
//
// Parameters:
//   - x: the argument.
//   - c: the coefficients. The first one is for the highest power.
func polynomial(x float64, c ...float64) float64 {
	sum := c[0]
	for _, v := range c[1:] {
		sum = float64(sum*x) + v
	}
	return sum
}

// KaiserBeta returns the form of a Kaiser window for a filter.
//
// Parameters:
//   - attenuation: the attenuation of the filter in dB.
//   - width: the half width of the transition relative to the end of the pass band.
func KaiserBeta(attenuation, width float64) float64 {
	switch {
	case attenuation >= 60:
		place := math.Log(width/.0005) / math.Log(2)
		line := func(i int) float64 {
			i = max(0, min(i, len(kaiserCoefficients)-1))
			return polynomial(attenuation, kaiserCoefficients[i][:]...)
		}
		low, high := line(int(place)), line(1+int(place))
		return low + float64((high-low)*(place-math.Trunc(place)))
	case attenuation > 50:
		return .1102 * (attenuation - 8.7)
	case attenuation > 20.96:
		return float64(.58417*math.Pow(attenuation-20.96, .4)) + float64(.07886*(attenuation-20.96))
	}
	return 0
}

// LowPass describes a low-pass filter with a Kaiser window.
type LowPass struct {
	Taps   int     // The number of coefficients.
	Cutoff float64 // The frequency, where 1 is half of the sample rate.
	Beta   float64 // The form of the window.
	Rho    float64 // A correction for the length of the window, usually 0.5.
	Scale  float64 // The sum of the coefficients.
}

// Coefficients calculates the coefficients of the filter.
func (l LowPass) Coefficients() []float64 {
	last := l.Taps - 1
	scale := l.Scale / BesselI0(l.Beta)
	length := 1 / (float64(.5*float64(last)) + l.Rho)
	h := make([]float64, l.Taps)
	for i := range last/2 + 1 {
		z := float64(i) - float64(.5*float64(last))
		x := z * math.Pi
		y := z * length
		v := l.Cutoff
		if x != 0 {
			v = math.Sin(l.Cutoff*x) / x
		}
		v *= BesselI0(l.Beta*math.Sqrt(1-float64(y*y))) * scale
		h[i], h[last-i] = v, v
	}
	return h
}

// KaiserWindow calculates the properties of a window from those of the filter. A value that the user gave does not change.
//
// Parameters:
//   - attenuation: the attenuation in dB.
//   - cutoff: the frequency, where 1 is half of the sample rate.
//   - width: the half width of the transition.
//   - beta: the form of the window. If it is negative, the function calculates it.
//   - taps: the number of coefficients. If it is 0, the function calculates it.
func KaiserWindow(attenuation, cutoff, width, beta float64, taps int) (float64, int) {
	if beta < 0 {
		beta = KaiserBeta(attenuation, width*.5/cutoff)
	}
	if taps != 0 {
		return beta, taps
	}
	length := (attenuation - 7.95) / (2.285 * math.Pi * 2)
	if attenuation >= 60 {
		length = polynomial(beta, -1.577737e-05, .0007528358, .6248022, .06186902)
	}
	return beta, int(math.Ceil(length/width + 1))
}

// Transition describes a low-pass filter by the frequencies where it changes.
type Transition struct {
	PassEnd, StopStart float64 // The frequencies.
	Nyquist            float64 // Half of the sample rate, in the same unit.
	Attenuation        float64 // The attenuation of the higher frequencies in dB.
	Beta               float64 // The form of the window, or -1 to calculate it.
	Phases             int     // If it is more than 1, the filter has this number of coefficients for each input sample.
	Modulo             int     // The number of coefficients minus 1 is a multiple of this. Zero has no effect.
}

// Design calculates the filter.
//
// Parameters:
//   - taps: the number of coefficients, or 0 to calculate it.
func (t Transition) Design(taps int) LowPass {
	phases := max(t.Phases, 1)
	rho := .75
	if phases == 1 {
		rho = .5
	} else if t.Attenuation < 120 {
		rho = .63
	}
	pass, stop := t.PassEnd/t.Nyquist, t.StopStart/t.Nyquist
	width := .5 * (stop - pass) / float64(phases)
	stop /= float64(phases)
	width = min(width, .5*stop)
	cutoff := stop - width
	beta, n := KaiserWindow(t.Attenuation, cutoff, width, t.Beta, taps)
	if taps == 0 {
		if phases > 1 {
			n = n/phases*phases + phases - 1
		} else {
			modulo := max(t.Modulo, 1)
			n = (n+modulo-2)/modulo*modulo + 1
		}
	}
	return LowPass{Taps: n, Cutoff: cutoff, Beta: beta, Rho: rho, Scale: float64(phases)}
}

// PowerSpectrum returns the power of each frequency from 0 to half of the sample rate.
//
// Parameters:
//   - signal: the signal. Its length must be a power of 2.
func PowerSpectrum(signal []float64) []float64 {
	n := len(signal)
	work := append([]float64(nil), signal...)
	NewFFT(n).Real(work)
	power := make([]float64, n/2+1)
	power[0], power[n/2] = work[0]*work[0], work[1]*work[1]
	for i := 1; i < n/2; i++ {
		power[i] = float64(work[2*i]*work[2*i]) + float64(work[2*i+1]*work[2*i+1])
	}
	return power
}

// Spline is a smooth curve through points.
type Spline struct{ x, y, second []float64 }

// NewSpline makes a natural cubic spline.
//
// Parameters:
//   - x: the positions of the points in increasing order.
//   - y: the values of the points.
func NewSpline(x, y []float64) *Spline {
	n := len(x)
	second, u := make([]float64, n), make([]float64, n)
	for i := 1; i < n-1; i++ {
		s := (x[i] - x[i-1]) / (x[i+1] - x[i-1])
		p := float64(s*second[i-1]) + 2
		second[i] = (s - 1) / p
		u[i] = (y[i+1]-y[i])/(x[i+1]-x[i]) - (y[i]-y[i-1])/(x[i]-x[i-1])
		u[i] = (6*u[i]/(x[i+1]-x[i-1]) - float64(s*u[i-1])) / p
	}
	for i := n - 2; i >= 0; i-- {
		second[i] = float64(second[i]*second[i+1]) + u[i]
	}
	return &Spline{x, y, second}
}

// At returns the value of the curve.
//
// Parameters:
//   - x: the position.
func (s *Spline) At(x float64) float64 {
	high := 1 + sort.Search(len(s.x)-2, func(i int) bool { return s.x[i+1] > x })
	low := high - 1
	d := s.x[high] - s.x[low]
	a, b := (s.x[high]-x)/d, (x-s.x[low])/d
	cube := func(v float64) float64 { return float64(v*v*v) - v }
	return float64(a*s.y[low]) + float64(b*s.y[high]) +
		float64((float64(cube(a)*s.second[low])+float64(cube(b)*s.second[high]))*d*d/6)
}

// ChangePhase changes a filter with a linear phase to a filter with a different phase, but with the same effect on the
// levels. It returns the new coefficients and the number of coefficients after the peak.
//
// Parameters:
//   - h: the coefficients.
//   - phase: 0 for the minimum phase, 50 for a linear phase, 100 for the maximum phase, or a value between them.
func ChangePhase(h []float64, phase float64) (result []float64, postPeak int) {
	linear := phase / 50 // The distance from the minimum phase.
	if phase > 50 {
		linear = (100 - phase) / 50
	}
	size := 32
	for i := len(h); i > 1; i >>= 1 {
		size <<= 1
	}
	fft := NewFFT(size)
	work := make([]float64, size+2) // Two more, for the last frequency.
	copy(work, h)
	fft.Real(work)
	work[size], work[1] = work[1], 0

	// Calculate the logarithm of the levels, and the number of the half turns that the phase makes.
	turns := make([]float64, size/2+1)
	last2, sum2, last1, sum1 := 0., 0., 0., 0.
	jump := func(delta, turn float64) float64 {
		if delta < -turn*.7 {
			return turn
		} else if delta > turn*.7 {
			return -turn
		}
		return 0
	}
	for i := 0; i <= size; i += 2 {
		re, im := work[i], work[i+1]
		angle := math.Atan2(im, re)
		sum2 += jump(angle-last2, 2*math.Pi)
		last2 = angle
		angle += sum2
		sum1 += math.Abs(jump(angle-last1, math.Pi))
		last1 = angle
		turns[i/2] = sum1
		work[i], work[i+1] = -26, 0
		if level := math.Sqrt(float64(re*re) + float64(im*im)); level > 0 {
			work[i] = math.Log(level)
		}
	}
	work[1] = work[size]
	inverse := func() {
		fft.InverseReal(work)
		for i := range work[:size] {
			work[i] *= 2 / float64(size)
		}
	}
	inverse()
	for i := 1; i < size/2; i++ { // Remove the part before the start.
		work[i] *= 2
		work[i+size/2] = 0
	}
	fft.Real(work)

	total := turns[size/2]
	for i := 2; i < size; i += 2 { // Interpolate between the linear phase and the minimum phase.
		work[i+1] = float64(linear*float64(i)/float64(size)*total) + float64((1-linear)*(work[i+1]+turns[i/2])) - turns[i/2]
	}
	work[0], work[1] = math.Exp(work[0]), math.Exp(work[1])
	for i := 2; i < size; i += 2 {
		level := math.Exp(work[i])
		sin, cos := math.Sincos(work[i+1])
		work[i], work[i+1] = level*cos, level*sin
	}
	inverse()

	peak := 0
	sum, peakSum := 0., 0.
	for i := range int(total/math.Pi+.5) + 1 {
		if sum += work[i]; math.Abs(sum) > math.Abs(peakSum) {
			peak, peakSum = i, sum
		}
	}
	for peak > 0 && math.Abs(work[peak-1]) > math.Abs(work[peak]) && work[peak-1]*work[peak] > 0 {
		peak--
	}

	n := len(h)
	begin := 0
	switch linear {
	case 0:
	case 1:
		begin = peak - n/2
	default:
		before := int(float64((.997-float64((2-linear)*.22))*float64(n)) + .5)
		after := int(float64((.997-float64(linear*.22))*float64(n)) + .5)
		begin = peak - before&^3
		n = peak + 1 + (after+3)&^3 - begin
	}
	result = make([]float64, n)
	for i := range result {
		result[i] = work[(begin+i+size)&(size-1)]
	}
	if phase > 50 {
		slices.Reverse(result)
		return result, peak - begin
	}
	return result, begin + n - (peak + 1)
}
