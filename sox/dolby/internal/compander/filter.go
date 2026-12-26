// Filters that a decoder can reverse
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License version 2
// as published by the Free Software Foundation.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

package compander

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// Linear is a filter for which the next output is "gain*input + rest". The two numbers are known before the input is. This makes
// it possible to calculate the input from the output.
type Linear interface {
	// Ahead returns the two numbers for the next sample.
	Ahead() (gain, rest float64)

	// Next processes a sample.
	Next(in float64) float64
}

// Section is a filter with one pole and one zero.
type Section struct {
	b0, b1, a1 float64
	state      float64
}

// NewSection returns a filter.
//
// Parameters:
//   - zero, pole: the frequencies, as results of [Warp].
//   - gain: the gain far above the two frequencies.
func NewSection(zero, pole, gain float64) Section {
	var s Section
	s.Set(zero, pole, gain)
	return s
}

// Set changes the frequencies and the gain. The parameters are the same as those of [NewSection].
func (s *Section) Set(zero, pole, gain float64) {
	scale := gain / (1 + pole)
	s.b0 = float64((1 + zero) * scale)
	s.b1 = float64((zero - 1) * scale)
	s.a1 = float64((pole - 1) / (1 + pole))
}

// Ahead implements [Linear].
func (s *Section) Ahead() (gain, rest float64) { return s.b0, s.state }

// Next implements [Linear].
func (s *Section) Next(in float64) float64 {
	out := float64(s.b0*in) + s.state
	s.state = float64(s.b1*in) - float64(s.a1*out)
	return out
}

// NewShelf returns a filter that has the same gain as an analog filter at the frequency 0, where the gain is 1, and at half of the
// sample rate.
//
// Parameters:
//   - zero: the frequency of the zero in Hz. It can be infinite.
//   - pole: the frequency of the pole in Hz.
//   - rate: the sample rate.
func NewShelf(zero, pole, rate float64) Section {
	top := rate / 2
	gain := math.Sqrt((1 + square(top/zero)) / (1 + square(top/pole)))
	return newMatchedSection(1, gain, -libm.Exp(-2*math.Pi*pole/rate))
}

// newMatchedSection returns a filter from its gains.
//
// Parameters:
//   - low, high: the gains at the frequency 0 and at half of the sample rate.
//   - a1: the coefficient of the pole.
func newMatchedSection(low, high, a1 float64) Section {
	low, high = float64((1+a1)*low/2), float64((1-a1)*high/2)
	return Section{b0: low + high, b1: low - high, a1: a1}
}

// Slide changes the filter to a low-pass filter for which the gain at the frequency 0 is control/(1 + control) and the cutoff
// frequency is (1 + control)*frequency. Thus the difference between its input and its output has a constant gain at that frequency.
// It is fast enough for each sample.
//
// The cutoff is often far above half of the sample rate. With a tilt of 1, which is the usual conversion to a digital filter, the
// difference has the correct phase, but its gain is too large at high frequencies. With a tilt of 0.25, its gain is correct up to
// 0.4 times the sample rate, but its phase is not.
//
// Refer to M. A. Al-Alaoui, "Novel digital integrator and differentiator", 1993.
//
// Parameters:
//   - control: the control value.
//   - frequency: the frequency in Hz.
//   - tilt: the type of the conversion, 0.25 to 1.
//   - rate: the sample rate.
func (s *Section) Slide(control, frequency, tilt, rate float64) {
	step := 2 * math.Pi / (1 + tilt) * frequency / rate
	pole := float64(step * (1 + control))
	s.b0 = step * control / (1 + pole)
	s.b1 = float64(s.b0 * tilt)
	s.a1 = (float64(pole*tilt) - 1) / (1 + pole)
}

// Warp changes a frequency so that a digital filter has the cutoff frequency of the analog filter.
//
// Parameters:
//   - frequency: the frequency in Hz.
//   - rate: the sample rate.
func Warp(frequency, rate float64) float64 {
	x := min(frequency/rate, .47) * math.Pi
	// This approximation of the tangent has an error of less than 0.1 % up to a fifth of the sample rate.
	square := float64(x * x)
	return x * (15 - square) / (15 - float64(6*square))
}

// Biquad is a filter with two poles and two zeros.
type Biquad struct {
	b0, b1, b2, a1, a2 float64
	first, second      float64
}

// NewLowPass returns a filter that decreases the level of the frequencies above the cutoff by 12 dB per octave.
//
// Parameters:
//   - cutoff: the frequency as a result of [Warp].
//   - quality: the gain at the cutoff.
func NewLowPass(cutoff, quality float64) *Biquad { return NewBiquad(cutoff, quality, [3]float64{1}) }

// NewHighPass returns a filter that decreases the level of the frequencies below the cutoff by 12 dB per octave. The parameters are
// the same as those of [NewLowPass].
func NewHighPass(cutoff, quality float64) *Biquad {
	return NewBiquad(cutoff, quality, [3]float64{2: 1})
}

// NewBiquad returns a filter from its analog transfer function.
//
// Parameters:
//   - frequency: the frequency of the poles as a result of [Warp].
//   - quality: the quality of the poles.
//   - zeros: the factors of the powers 0, 1 and 2 of the relative complex frequency in the numerator.
func NewBiquad(frequency, quality float64, zeros [3]float64) *Biquad {
	square, damping := float64(frequency*frequency), frequency/quality
	scale := 1 / (1 + damping + square)
	low, middle, high := float64(zeros[0]*square*scale), float64(zeros[1]*frequency*scale), float64(zeros[2]*scale)
	return &Biquad{
		b0: low + middle + high, b1: float64(2 * (low - high)), b2: low - middle + high,
		a1: float64(2 * (square - 1) * scale), a2: float64((1 - damping + square) * scale),
	}
}

// NewNotch returns a filter that decreases the level near one frequency.
//
// Parameters:
//   - frequency: the frequency of the notch in Hz.
//   - zeros, poles: the damping of the zeros and of the poles. The gain at the frequency is zeros/poles.
//   - rate: the sample rate.
func NewNotch(frequency, zeros, poles, rate float64) *Biquad {
	top := min(frequency, rate/2)
	numerator := func(u float64) float64 { return square(1-u) + float64(4*zeros*zeros*u) }
	return NewMatched(frequency, poles, numerator, [2]float64{.7 * top, top}, rate)
}

// NewMatched returns a filter that has the same gain as an analog filter at the frequency 0 and at two other frequencies. The usual
// conversion to a digital filter would change the gain too much near half of the sample rate.
//
// Refer to M. Vicanek, "Matched Second Order Digital Filters", 2016.
//
// Parameters:
//   - frequency: the frequency of the poles in Hz.
//   - damping: the damping of the poles.
//   - zeros: the square of the numerator of the analog filter as a function of the square of the relative frequency.
//   - points: the two frequencies in Hz.
//   - rate: the sample rate.
func NewMatched(frequency, damping float64, zeros func(float64) float64, points [2]float64, rate float64) *Biquad {
	gain := func(f float64) float64 {
		u := square(f / frequency)
		return zeros(u) / (square(1-u) + float64(4*damping*damping*u))
	}
	angle := 2 * math.Pi * frequency / rate
	b := &Biquad{a2: libm.Exp(-2 * damping * angle)}
	if damping < 1 {
		b.a1 = float64(-2 * libm.Exp(-damping*angle) * libm.Cos(math.Sqrt(1-float64(damping*damping))*angle))
	} else {
		distance := math.Sqrt(float64(damping*damping) - 1)
		b.a1 = -libm.Exp(-(damping+distance)*angle) - libm.Exp(-(damping-distance)*angle)
	}

	even, odd := square(1+b.a1+b.a2), square(1-b.a1+b.a2)
	row := func(f float64) (first, second, want float64) {
		first = square(libm.Sin(math.Pi * f / rate))
		second = float64(4 * first * (1 - first))
		constant := float64(even * (1 - first))
		return first, second, float64(gain(f)*(constant+float64(odd*first)-float64(4*b.a2*second))) - constant
	}
	a, c, first := row(points[0])
	d, e, second := row(points[1])
	determinant := float64(a*e) - float64(c*d)
	x := math.Sqrt(even)
	y := math.Sqrt(max(0, (float64(first*e)-float64(c*second))/determinant))
	z := (float64(a*second) - float64(d*first)) / determinant

	mean := float64((x + y) / 2)
	b.b0 = float64(mean+math.Sqrt(max(0, float64(mean*mean)+z))) / 2
	b.b1 = (x - y) / 2
	b.b2 = -z / 4 / b.b0
	return b
}

// square returns the square of a number.
func square(v float64) float64 { return float64(v * v) }

// Ahead implements [Linear].
func (b *Biquad) Ahead() (gain, rest float64) { return b.b0, b.first }

// Next implements [Linear].
func (b *Biquad) Next(in float64) float64 {
	out := float64(b.b0*in) + b.first
	b.first = float64(b.b1*in) - float64(b.a1*out) + b.second
	b.second = float64(b.b2*in) - float64(b.a2*out)
	return out
}

// Cascade is a filter that consists of filters in their order.
type Cascade []Linear

// Ahead implements [Linear].
func (c Cascade) Ahead() (gain, rest float64) {
	gain = 1
	for _, filter := range c {
		g, r := filter.Ahead()
		gain *= g
		rest = float64(rest*g) + r
	}
	return gain, rest
}

// Next implements [Linear].
func (c Cascade) Next(in float64) float64 {
	for _, filter := range c {
		in = filter.Next(in)
	}
	return in
}

// Gain is a filter that has the same gain at all frequencies.
type Gain float64

// Ahead implements [Linear].
func (g Gain) Ahead() (gain, rest float64) { return float64(g), 0 }

// Next implements [Linear].
func (g Gain) Next(in float64) float64 { return in * float64(g) }

// Remainder is a filter for the part of the sound that some other filters do not let through.
type Remainder []Linear

// Ahead implements [Linear].
func (r Remainder) Ahead() (gain, rest float64) {
	gain = 1
	for _, filter := range r {
		g, s := filter.Ahead()
		gain -= g
		rest -= s
	}
	return gain, rest
}

// Next implements [Linear].
func (r Remainder) Next(in float64) float64 {
	out := in
	for _, filter := range r {
		out -= filter.Next(in)
	}
	return out
}
