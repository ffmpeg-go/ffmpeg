// Effect: change sample rate  Copyright (c) 2008,12 robs@users.sourceforge.net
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

// Ported to Go from src/rate_filters.h, src/rate_half_fir.h, src/rate_poly_fir.h, src/rate_poly_fir0.h and src/rate.c in
// sox_ng 14.9.0.1.

package rate

import (
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/sox/internal/dsp"
)

// queue is the connection between two stages.
type queue = dsp.FIFO[float64]

// stage changes the sample rate of one channel by a part of the total ratio.
type stage interface {
	// Queue returns the input.
	Queue() *queue

	// Process makes the output samples that are possible with the input until now.
	Process(out *queue)
}

// window is the input of a stage that uses some samples before and after the current position.
type window struct {
	queue
	before int // The number of samples before the position.
	around int // The number of samples before and after the position.
}

// newWindow makes an input that starts with silence.
//
// Parameters:
//   - before, after: the number of samples before and after the current position.
//   - silence: the number of samples at the start.
func newWindow(before, after, silence int) window {
	w := window{before: before, around: before + after}
	w.Zeros(silence)
	return w
}

// available returns the number of positions that have all samples around them.
func (w *window) available() int { return max(0, w.Len()-w.around) }

// halfFilters has filters that remove the upper half of the frequencies. Each has the coefficients of the samples at odd
// distances. The other ones are zero, but the coefficient at the center is 0.5.
var halfFilters = [...]struct {
	attenuation  float32
	coefficients []float64
}{
	{136.51, []float64{0.3115465451887802, -0.08734497241282892, 0.03681452335604365,
		-0.01518925831569441, 0.005454118437408876, -0.001564400922162005,
		0.0003181701445034203, -3.48001341225749e-5}},
	{152.32, []float64{0.3122703613711853, -0.08922155288172305, 0.03913974805854332,
		-0.01725059723447163, 0.006858970092378141, -0.002304518467568703,
		0.0006096426006051062, -0.0001132393923815236, 1.119795386287666e-5}},
	{168.07, []float64{0.3128545521327376, -0.09075671986104322, 0.04109637155154835,
		-0.01906629512749895, 0.008184039342054333, -0.0030766775017262,
		0.0009639607022414314, -0.0002358552746579827, 4.025184282444155e-5,
		-3.629779111541012e-6}},
	{183.78, []float64{0.3133358837508807, -0.09203588680609488, 0.04276515428384758,
		-0.02067356614745591, 0.00942253142371517, -0.003856330993895144,
		0.001363470684892284, -0.0003987400965541919, 9.058629923971627e-5,
		-1.428553070915318e-5, 1.183455238783835e-6}},
	{199.44, []float64{0.3137392991811407, -0.0931182192961332, 0.0442050575271454,
		-0.02210391200618091, 0.01057473015666001, -0.00462766983973885,
		0.001793630226239453, -0.0005961819959665878, 0.0001631475979359577,
		-3.45557865639653e-5, 5.06188341942088e-6, -3.877010943315563e-7}},
	{212.75, []float64{0.3140822554324578, -0.0940458550886253, 0.04545990399121566,
		-0.02338339450796002, 0.01164429409071052, -0.005380686021429845,
		0.002242915773871009, -0.000822047600000082, 0.0002572510962395222,
		-6.607320708956279e-5, 1.309926399120154e-5, -1.790719575255006e-6,
		1.27504961098836e-7}},
}

// half is a stage that divides the rate by two.
type half struct {
	window
	coefficients []float64 // Refer to halfFilters.
}

// newHalf makes the stage.
//
// Parameters:
//   - attenuation: the attenuation of the filter in dB.
func newHalf(attenuation float64) func() stage {
	n := 0
	for n+1 < len(halfFilters) && attenuation > float64(halfFilters[n].attenuation) {
		n++
	}
	c := halfFilters[n].coefficients
	return func() stage { return &half{newWindow(2*len(c), 2*len(c), 2*len(c)), c} }
}

// Process implements stage.
func (h *half) Process(out *queue) {
	n := (h.available() + 1) / 2
	in := h.Peek()
	result := out.Extend(n)
	for i := range result {
		before, after := in[2*i:][:h.before], in[2*i+h.before:][:h.before]
		sum := float64(after[0] * .5)
		for j, c := range h.coefficients {
			sum += float64((before[len(before)-1-2*j] + after[2*j+1]) * c)
		}
		result[i] = sum
	}
	h.Next(2 * n)
}

// clock is a position between input samples. It counts in units of 2^-32 samples.
type clock uint64

// newClock changes a number of samples to a clock.
//
// Parameters:
//   - samples: the number.
func newClock(samples float64) clock { return clock(float64(samples*(1<<32)) + .5) }

// samples returns the number of complete samples.
func (c clock) samples() int { return int(c >> 32) }

// steps returns the number of output samples until a position.
//
// Parameters:
//   - end: the position in samples.
//   - step: the distance of two output samples.
func (c clock) steps(end int, step clock) int {
	if c.samples() >= end {
		return 0
	}
	return int((clock(end)<<32 - c + step - 1) / step)
}

// cubic is a stage that draws a curve through four samples. It is fast, but it does not remove frequencies.
type cubic struct {
	window
	at, step clock
}

// newCubic makes the stage.
//
// Parameters:
//   - ratio: the number of input samples for each output sample.
func newCubic(ratio float64) func() stage {
	step := newClock(ratio)
	return func() stage { return &cubic{window: newWindow(1, max(3, step.samples())-1, 1), step: step} }
}

// Process implements stage.
func (c *cubic) Process(out *queue) {
	in, result := c.Peek(), out.Extend(c.at.steps(c.available(), c.step))
	for i := range result {
		s := in[c.at.samples():][:4]
		x := float64(uint32(c.at)) * (1. / (1 << 32))
		b := float64(.5*(s[2]+s[0])) - s[1]
		a := (1. / 6) * (s[3] - s[2] + s[0] - s[1] - float64(4*b))
		d := s[2] - s[1] - float64(a) - b
		result[i] = float64((float64((float64(a*x)+b)*x)+d)*x) + s[1]
		c.at += c.step
	}
	c.Next(c.at.samples())
	c.at = clock(uint32(c.at))
}

// polyphase is a FIR filter with different coefficients for each position between two input samples.
type polyphase struct {
	taps   int
	phases int
	order  int // The order of the polynomials between two phases.

	// coefficients has the polynomials for the first phase, then the ones for the second phase, and so on. A polynomial
	// starts with the coefficient of the highest power.
	coefficients []float64
}

// newPolyphase makes the polynomials.
//
// Parameters:
//   - h: the coefficients of the filter at the higher rate.
//   - taps: the number of input samples for each output sample.
//   - phases, order: refer to polyphase.
func newPolyphase(h []float64, taps, phases, order int) *polyphase {
	p := &polyphase{taps, phases, order, make([]float64, taps*phases*(order+1))}
	before, f1, f2 := h[0], 0., 0.
	for i := taps - 1; i >= 0; i-- {
		for j := phases - 1; j >= 0; j-- {
			f0 := before
			before = 0
			if n := i*phases + j - 1; n > 0 {
				before = h[n-1]
			}
			var b, c, d float64
			switch order {
			case 1:
				b = f1 - f0
			case 2:
				c = float64(.5*(f2+f0)) - f1
				b = f1 - c - f0
			case 3:
				c = float64(.5*(f1+before)) - f0
				d = (1 / 6.) * (f2 - f1 + before - f0 - float64(4*c))
				b = f1 - f0 - float64(d) - c
			}
			polynomial := p.coefficients[(j*taps+taps-1-i)*(order+1):][:order+1]
			terms := [...]float64{d, c, b, f0}
			copy(polynomial, terms[3-order:])
			f1, f2 = f0, f1
		}
	}
	return p
}

// phase returns the polynomials for a phase.
//
// Parameters:
//   - n: the number of the phase.
func (p *polyphase) phase(n int) []float64 {
	size := p.taps * (p.order + 1)
	return p.coefficients[n*size:][:size]
}

// filter calculates an output sample.
//
// Parameters:
//   - in: the input samples.
//   - phase: the number of the phase.
//   - x: the position between this phase and the subsequent one, from 0 to 1.
func (p *polyphase) filter(in []float64, phase int, x float64) float64 {
	c := p.phase(phase)
	sum := 0.
	switch p.order {
	case 0:
		in = in[:len(c)]
		for i, v := range c {
			sum += float64(v * in[i])
		}
	case 1:
		for _, v := range in[:p.taps] {
			sum += float64((float64(c[0]*x) + c[1]) * v)
			c = c[2:]
		}
	case 2:
		for _, v := range in[:p.taps] {
			sum += float64((float64((float64(c[0]*x)+c[1])*x) + c[2]) * v)
			c = c[3:]
		}
	case 3:
		for _, v := range in[:p.taps] {
			sum += float64((float64((float64((float64(c[0]*x)+c[1])*x)+c[2])*x) + c[3]) * v)
			c = c[4:]
		}
	}
	return sum
}

// window makes the input for the filter.
func (p *polyphase) window() window { return newWindow(0, p.taps-1, (p.taps-1)/2) }

// rational is a stage that changes the rate by a ratio of two integers.
type rational struct {
	window
	*polyphase
	at, step int // The position and the distance of two output samples, in phases.
}

// Process implements stage.
func (r *rational) Process(out *queue) {
	end := r.available() * r.phases
	in, result := r.Peek(), out.Extend(max(0, (end-r.at+r.step-1)/r.step))
	for i := range result {
		result[i] = r.filter(in[r.at/r.phases:], r.at%r.phases, 0)
		r.at += r.step
	}
	r.Next(r.at / r.phases)
	r.at %= r.phases
}

// interpolated is a stage that changes the rate by any ratio. The number of phases is a power of 2.
type interpolated struct {
	window
	*polyphase
	at, step clock
}

// Process implements stage.
func (s *interpolated) Process(out *queue) {
	in, result := s.Peek(), out.Extend(s.at.steps(s.available(), s.step))
	shift := bits.TrailingZeros(uint(s.phases))
	for i := range result {
		fraction := uint32(s.at)
		phase := int(uint64(fraction) << shift >> 32)
		x := float64(fraction<<shift) * (1. / (1 << 32))
		result[i] = s.filter(in[s.at.samples():], phase, x)
		s.at += s.step
	}
	s.Next(s.at.samples())
	s.at = clock(uint32(s.at))
}

// preciseClock is a position between input samples with a fraction of 64 bits.
type preciseClock struct {
	samples  uint64
	fraction uint64
}

// newPreciseClock changes a number of samples to a clock.
//
// Parameters:
//   - samples: the number.
func newPreciseClock(samples float64) preciseClock {
	whole, fraction := math.Modf(samples)
	return preciseClock{uint64(whole), uint64(math.Ldexp(fraction, 64))}
}

// add returns the sum of two positions.
//
// Parameters:
//   - b: the second one.
func (c preciseClock) add(b preciseClock) preciseClock {
	fraction, carry := bits.Add64(c.fraction, b.fraction, 0)
	return preciseClock{c.samples + b.samples + carry, fraction}
}

// precise is the same as interpolated, but with a more accurate clock.
type precise struct {
	window
	*polyphase
	at, step preciseClock
}

// Process implements stage.
func (s *precise) Process(out *queue) {
	in, n := s.Peek(), s.available()
	shift := bits.TrailingZeros(uint(s.phases))
	for ; int(s.at.samples) < n; s.at = s.at.add(s.step) {
		phase := int(s.at.fraction >> (64 - shift))
		x := float64(s.at.fraction<<shift) * (1. / (1 << 64))
		out.Extend(1)[0] = s.filter(in[s.at.samples:], phase, x)
	}
	s.Next(int(s.at.samples))
	s.at.samples = 0
}
