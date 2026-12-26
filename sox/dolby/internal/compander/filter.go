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

	"github.com/ffmpeg-go/ffmpeg/internal/libm"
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
func NewLowPass(cutoff, quality float64) *Biquad {
	b := newPoles(cutoff, quality)
	b.b0 = float64((1 + b.a1 + b.a2) / 4)
	b.b1, b.b2 = float64(2*b.b0), b.b0
	return b
}

// NewHighPass returns a filter that decreases the level of the frequencies below the cutoff by 12 dB per octave. The parameters are
// the same as those of [NewLowPass].
func NewHighPass(cutoff, quality float64) *Biquad {
	b := newPoles(cutoff, quality)
	b.b0 = float64((1 - b.a1 + b.a2) / 4)
	b.b1, b.b2 = float64(-2*b.b0), b.b0
	return b
}

// newPoles returns a filter that has only its poles. The parameters are the same as those of [NewLowPass].
func newPoles(cutoff, quality float64) *Biquad {
	square, damping := float64(cutoff*cutoff), cutoff/quality
	scale := 1 / (1 + damping + square)
	return &Biquad{a1: float64(2 * (square - 1) * scale), a2: float64((1 - damping + square) * scale)}
}

// NewNotch returns a filter that decreases the level near one frequency. It has the same gain as an analog filter at the frequency 0 and at two frequencies near the notch.
// The usual conversion to a digital filter would change the gain too much, because the notch is near half of the sample rate.
//
// Refer to M. Vicanek, "Matched Second Order Digital Filters", 2016.
//
// Parameters:
//   - frequency: the frequency of the notch in Hz.
//   - zeros, poles: the damping of the zeros and of the poles. The gain at the frequency is zeros/poles.
//   - rate: the sample rate.
func NewNotch(frequency, zeros, poles, rate float64) *Biquad {
	gain := func(f float64) float64 {
		u := f / frequency
		u = float64(u * u)
		rest := float64((1 - u) * (1 - u))
		return (rest + float64(4*zeros*zeros*u)) / (rest + float64(4*poles*poles*u))
	}
	angle := 2 * math.Pi * frequency / rate
	n := &Biquad{a2: libm.Exp(-2 * poles * angle)}
	n.a1 = float64(-2 * libm.Exp(-poles*angle) * libm.Cos(math.Sqrt(1-float64(poles*poles))*angle))

	even, odd := 1+n.a1+n.a2, 1-n.a1+n.a2
	even, odd = float64(even*even), float64(odd*odd)
	row := func(f float64) (a, b, want float64) {
		sin := libm.Sin(math.Pi * f / rate)
		a = float64(sin * sin)
		b = float64(4 * a * (1 - a))
		constant := float64(even * (1 - a))
		return a, b, float64(gain(f)*(constant+float64(odd*a)-float64(4*n.a2*b))) - constant
	}
	top := min(frequency, rate/2)
	a, b, first := row(.7 * top)
	c, d, second := row(1 * top)
	determinant := float64(a*d) - float64(b*c)
	x := math.Sqrt(even)
	y := math.Sqrt(max(0, (float64(first*d)-float64(b*second))/determinant))
	z := (float64(a*second) - float64(c*first)) / determinant

	mean := float64((x + y) / 2)
	n.b0 = float64(mean+math.Sqrt(max(0, float64(mean*mean)+z))) / 2
	n.b1 = (x - y) / 2
	n.b2 = -z / 4 / n.b0
	return n
}

// Ahead implements [Linear].
func (b *Biquad) Ahead() (gain, rest float64) { return b.b0, b.first }

// Next implements [Linear].
func (b *Biquad) Next(in float64) float64 {
	out := float64(b.b0*in) + b.first
	b.first = float64(b.b1*in) - float64(b.a1*out) + b.second
	b.second = float64(b.b2*in) - float64(b.a2*out)
	return out
}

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
