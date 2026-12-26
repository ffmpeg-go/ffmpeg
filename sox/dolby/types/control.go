// The control of the side paths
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

	"github.com/avsuite-go/ffmpeg/sox/dolby/internal/compander"
)

// fixedLimit is the largest control value of a fixed band. This is the value for a sound 10 dB above the reference level.
const fixedLimit = 12

// The overshoot suppression of a band. The patent and the paper do not give exact numbers for it.
const (
	suppress = .32
	recovery = 6
)

// control calculates the control value of a band from the level of its output.
type control struct {
	compander.Integrator // The last integrator.

	gain   float64 // The control value for 1 V.
	charge float64 // The part of the difference that changes in one sample.
	first  float64 // The value of the first integrator.
}

// newControl returns a control.
//
// Parameters:
//   - gain: the control value for 1 V.
//   - first, second: the time constants of the integrators in seconds.
//   - limit: the largest control value.
//   - rate: the sample rate.
func newControl(gain, first, second, limit, rate float64) control {
	return control{
		Integrator: compander.NewIntegrator(second, limit, recovery, rate), gain: gain, charge: compander.Step(first, rate),
	}
}

// next processes a sample.
//
// Parameters:
//   - main: the voltage without its sign, after the modulation control.
//   - other: a second voltage. The integrators use the larger one.
//   - sudden: a minimum for the value of the overshoot suppression.
func (c *control) next(main, other, sudden float64) {
	c.first += float64((float64(max(main, other, 0)*c.gain) - c.first) * c.charge)
	c.Follow(c.first, max(float64(main*c.gain*suppress), sudden))
}

// modulation makes the signals for the modulation control from the output of the encoder. A loud sound outside of a band decreases
// the sensitivity of the band. It is the last stage of the encoder and the first one of the decoder, but it does not change the
// sound.
type modulation struct {
	low, middle, high float64 // The levels of low, middle and high frequencies.
	smooth            float64 // The mean of high.

	lowPass, highPass [2]compander.Section
	treble            compander.Section
	part              float64

	pending float64 // The last input of the decoder.
}

// newModulation returns the modulation control.
//
// Parameters:
//   - rate: the sample rate.
func newModulation(rate float64) *modulation {
	low := func(cutoff float64) compander.Section { return compander.NewShelf(math.Inf(1), cutoff, rate) }
	high := func(cutoff float64) compander.Section {
		return compander.NewSection(0, compander.Warp(cutoff, rate), 1)
	}
	return &modulation{
		lowPass: [2]compander.Section{low(200), low(400)}, highPass: [2]compander.Section{high(200), high(400)},
		treble: high(3000), part: compander.Step(.002, rate),
	}
}

// Encode implements [compander.Stage].
func (m *modulation) Encode(in float64) float64 {
	m.low = math.Abs(m.lowPass[1].Next(m.lowPass[0].Next(in)))
	m.middle = math.Abs(m.highPass[1].Next(m.highPass[0].Next(in)))
	m.high = math.Abs(m.treble.Next(in))
	m.smooth += float64((m.high - m.smooth) * m.part)
	return in
}

// Decode implements [compander.Stage]. The other stages of the encoder use the levels of the last sample, because the
// current output is not known. Thus the other stages of the decoder must do the same.
func (m *modulation) Decode(in float64) float64 {
	m.Encode(m.pending)
	m.pending = in
	return in
}
