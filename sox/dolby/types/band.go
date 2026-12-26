// The side paths of the stages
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

package types

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/sox/dolby/internal/compander"
)

// unlimited is a side path without diodes that limit its output. The overshoot suppression decreases sudden loud sounds.
type unlimited struct{}

// Limit implements [compander.Side].
func (unlimited) Limit() float64 { return math.MaxFloat64 }

// fixedBand is a filter with a gain that a loud sound decreases.
type fixedBand struct {
	compander.Linear
	control
	offset      float64
	attenuation float64
}

// newFixedBand returns a fixed band.
//
// Parameters:
//   - filter: the filter.
//   - c: the control.
//   - offset: the control value at which the gain is one half.
func newFixedBand(filter compander.Linear, c control, offset float64) fixedBand {
	f := fixedBand{Linear: filter, control: c, offset: offset}
	f.attenuate()
	return f
}

// Ahead implements [compander.Linear].
func (f *fixedBand) Ahead() (gain, rest float64) {
	gain, rest = f.Linear.Ahead()
	return gain * f.attenuation, rest * f.attenuation
}

// attenuate calculates the gain from the control value.
func (f *fixedBand) attenuate() { f.attenuation = 1 / (1 + libm.FastExp(f.Value()-f.offset)) }

// highBand is the side path for high frequencies. It has a fixed band and a sliding band. At each frequency, the output is
// approximately that of the band with the larger output ("action substitution").
type highBand struct {
	unlimited
	highBandValues
	rate float64

	fixed fixedBand         // Its filter is the filter at the input of the side path.
	shelf compander.Section // Between the fixed band and the sliding band.
	slide compander.Section

	fixedWeight, passband, slideWeight compander.Section // The filters before the detectors.

	sliding    control
	modulation *modulation
}

// highBandValues has the properties of a [highBand].
type highBandValues struct {
	gain   float64
	fixed  float64 // The sensitivity of the control of the fixed band.
	offset float64 // The control value at which the gain of the fixed band is one half.
	slide  float64 // The sensitivity of the control of the sliding band.
	weight float64 // The cutoff of the filter before the detector of the sliding band, in Hz.
	limit  float64 // The largest control value of the sliding band. It comes from the published curves.
	speed  float64 // A factor for the speed of the first integrator of the sliding band, or 0.

	fixedControl, slideControl float64 // The gains of the modulation control.
}

// The frequency at which the sliding band starts, in Hz.
const slideStart = 200

// newHighBand returns a side path.
//
// Parameters:
//   - v: the properties.
//   - skew: a filter for the input that decreases the highest frequencies.
//   - m: the modulation control.
//   - unit: the control value for 1 V if the sensitivity is 1.
//   - rate: the sample rate.
func newHighBand(v highBandValues, skew compander.Linear, m *modulation, unit, rate float64) *highBand {
	high := func(cutoff float64) compander.Section {
		return compander.NewSection(0, compander.Warp(cutoff, rate), 1)
	}
	input := compander.Cascade{section(high(406)), skew}
	h := &highBand{
		highBandValues: v, rate: rate, modulation: m,
		fixed:       newFixedBand(input, newControl(v.fixed*unit, .008, .16, fixedLimit, rate), v.offset),
		shelf:       compander.NewShelf(12800, 3200, rate),
		fixedWeight: high(400), passband: high(800), slideWeight: high(v.weight),
		sliding: newControl(v.slide*unit, .008/max(v.speed, 1), .08, v.limit, rate),
	}
	h.move()
	return h
}

// move sets the sliding filter for the control value.
func (h *highBand) move() {
	c := h.sliding.Value()
	c = float64(c * math.Sqrt(c))
	h.slide.Slide(c, slideStart, .25, h.rate)
}

// Ahead implements [compander.Linear].
func (h *highBand) Ahead() (gain, rest float64) {
	gain, rest = h.fixed.Linear.Ahead()
	shelf, shelfRest := h.shelf.Ahead()
	slide, slideRest := h.slide.Ahead()
	// Refer to Next: the output is "input + slide(shelf(attenuation*input) - input)".
	factor := 1 + float64(slide*(float64(shelf*h.fixed.attenuation)-1))
	return h.gain * factor * gain, h.gain * (float64(factor*rest) + float64(slide*shelfRest) + slideRest)
}

// Next implements [compander.Linear].
func (h *highBand) Next(in float64) float64 {
	in = h.fixed.Linear.Next(in)
	fixed := in * h.fixed.attenuation
	reference := h.shelf.Next(fixed)
	out := in + h.slide.Next(reference-in)

	m := h.modulation
	weighted := h.fixedWeight.Next(reference)
	main := math.Abs(weighted) - float64(h.fixedControl*m.low)
	h.fixed.next(main, math.Abs(h.passband.Next(weighted)), 0)
	h.fixed.attenuate()

	weighted = math.Abs(h.slideWeight.Next(out - float64(portion*fixed)))
	h.sliding.next(weighted-float64(h.slideControl*m.high), weighted-float64(h.slideControl*m.smooth), h.fixed.Sudden)
	h.move()
	return h.gain * out
}

// lowBand is the side path for low frequencies. It has only a fixed band.
type lowBand struct {
	unlimited
	fixedBand
	weight, passband compander.Section // The filters before the detectors.
	modulation       *modulation
}

// newLowBand returns a side path.
//
// Parameters:
//   - m: the modulation control.
//   - unit: the control value for 1 V if the sensitivity is 1.
//   - rate: the sample rate.
func newLowBand(m *modulation, unit, rate float64) *lowBand {
	low := func(cutoff float64) compander.Section { return compander.NewShelf(math.Inf(1), cutoff, rate) }
	input := compander.Cascade{
		compander.Gain(lowGain), section(compander.NewSection(0, compander.Warp(33, rate), 1)), section(low(240)),
	}
	c := newControl(213*lowSense/lowGain*unit, .015, .3, fixedLimit, rate)
	return &lowBand{fixedBand: newFixedBand(input, c, 6), weight: low(400), passband: low(100), modulation: m}
}

// Next implements [compander.Linear].
func (l *lowBand) Next(in float64) float64 {
	out := l.Linear.Next(in) * l.attenuation
	weighted := l.weight.Next(out)
	l.next(math.Abs(weighted)-float64(lowGain*lowFixed*l.modulation.middle), math.Abs(l.passband.Next(weighted)), 0)
	l.attenuate()
	return out
}
