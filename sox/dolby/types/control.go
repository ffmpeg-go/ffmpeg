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

	"github.com/ffmpeg-go/ffmpeg/sox/dolby/internal/compander"
)

// The properties of the control. The patent and the paper do not give exact numbers for them. They have an effect
// only on sudden changes of the level.
const (
	fixedLimit = 12. // The largest control value of a fixed band. This is the value for a sound 10 dB above the reference level.
	suppress   = .32 // The gain of the overshoot suppression. It operates about 10 dB above the threshold for a constant sound.
	recovery   = 6.  // The difference between the integrators from which a diode decreases the control value quickly.
)

// control calculates the control value of a band from the level of its output. It has two integrators, thus a constant sound has a
// constant control value. A sudden loud sound goes to the last integrator directly ("overshoot suppression").
type control struct {
	gain, limit             float64
	charge, transfer, quick float64 // The parts of the difference that change in one sample. The last one is for sudden changes.
	first, second           float64 // The values of the integrators.
	sudden                  float64 // The value of the overshoot suppression.
}

// newControl returns a control.
//
// Parameters:
//   - gain: the control value for 1 V.
//   - first, second: the time constants of the integrators in seconds.
//   - limit: the largest control value.
//   - rate: the sample rate.
func newControl(gain, first, second, limit, rate float64) control {
	part := func(time float64) float64 { return min(1/(time*rate), 1) }
	return control{gain: gain, limit: limit, charge: part(first), transfer: part(second), quick: part(compander.ChargeTime)}
}

// next processes a sample.
//
// Parameters:
//   - main: the voltage without its sign, after the modulation control.
//   - other: a second voltage. The integrators use the larger one.
//   - sudden: a minimum for the value of the overshoot suppression.
func (c *control) next(main, other, sudden float64) {
	c.first += float64((float64(max(main, other, 0)*c.gain) - c.first) * c.charge)
	c.second += float64((c.first - c.second) * c.transfer)
	c.sudden = max(float64(main*c.gain*suppress), sudden)
	if c.sudden > c.second {
		c.second += float64((c.sudden - c.second) * c.quick)
	} else if v := c.first + recovery; v < c.second {
		c.second += float64((v - c.second) * c.quick)
	}
	c.second = min(c.second, c.limit)
}

// value returns the control value.
func (c *control) value() float64 { return c.second }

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
		treble: high(3000), part: min(1/(.002*rate), 1),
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
