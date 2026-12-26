// The control of the bands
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

package typesr

import (
	"math"

	"github.com/avsuite-go/ffmpeg/sox/dolby/internal/compander"
)

// The overshoot suppression. The paper does not give exact numbers for it. They have an effect only on sudden changes of the level.
const (
	suppress = .32 // The gain. It operates about 10 dB above the threshold for a constant sound.
	recovery = .25 // The part of the limit that a control value can be too large before it decreases quickly.
)

// timing has the properties of a [control].
type timing struct {
	first, second float64 // The time constants of the integrators in seconds.
	limit         float64 // The largest control value. This is the value for a sound 20 dB above the reference level.
}

// control calculates a control value from the output of a band. It has two integrators, one after the other. The first one is there
// two times. The second one uses the larger of the two values.
type control struct {
	compander.Integrator // The second integrator.

	gain            float64 // The control value for 1 V.
	charge          float64 // The part of the difference that changes in one sample.
	main, secondary float64 // The values of the first integrators.
}

// newControl returns a control.
//
// Parameters:
//   - gain: the control value for 1 V.
//   - t: the properties of the integrators.
//   - rate: the sample rate.
func newControl(gain float64, t timing, rate float64) control {
	return control{
		Integrator: compander.NewIntegrator(t.second, t.limit, recovery*t.limit, rate), gain: gain, charge: compander.Step(t.first, rate),
	}
}

// next processes a sample.
//
// Parameters:
//   - main: the voltage without its sign, after the modulation control.
//   - secondary: a second voltage without its sign.
//   - peak: the first voltage for the overshoot suppression.
//   - sudden: a minimum for the value of the overshoot suppression.
func (c *control) next(main, secondary, peak, sudden float64) {
	// The modulation control can make the first value negative. The limit prevents a delay after a loud sound.
	c.main = max(c.main+float64((float64(main*c.gain)-c.main)*c.charge), -1)
	c.secondary += float64((float64(secondary*c.gain) - c.secondary) * c.charge)
	c.Follow(max(c.main, c.secondary, 0), max(float64(peak*c.gain*suppress), sudden))
}

// opposition has levels of the sound outside of a band. A loud sound there decreases the sensitivity of the band.
type opposition struct {
	fixed, slide         float64
	peakFixed, peakSlide float64 // The peaks for a sine wave with the same mean, for the overshoot suppression.
}

// modulation calculates the levels for the modulation control.
type modulation struct {
	high, low opposition // For the bands for high and for low frequencies.

	bass, treble          compander.Cascade
	deepBass, sharpTreble *compander.Section
	fastPart, slowPart    float64
}

// newModulation returns the modulation control.
//
// Parameters:
//   - rate: the sample rate.
func newModulation(rate float64) *modulation {
	return &modulation{
		bass:     compander.Cascade{lowPass(400, rate), lowPass(800, rate)},
		treble:   compander.Cascade{highPass(800, rate), highPass(1600, rate)},
		deepBass: lowPass(200, rate), sharpTreble: highPass(3000, rate),
		fastPart: compander.Step(.001, rate), slowPart: compander.Step(.002, rate),
	}
}

// next processes a sample.
//
// Parameters:
//   - in: the sum of the sound and the bands for loud sounds.
func (m *modulation) next(in float64) {
	m.high.next(m.bass.Next(in), m.sharpTreble.Next(in), m.fastPart)
	m.low.next(m.treble.Next(in), m.deepBass.Next(in), m.slowPart)
}

// next processes a sample.
//
// Parameters:
//   - fixed, slide: the voltages for the two parts of a band.
//   - part: the part of the difference by which the peaks change in one sample.
func (o *opposition) next(fixed, slide, part float64) {
	o.fixed, o.slide = math.Abs(fixed), math.Abs(slide)
	o.peakFixed += float64((float64(math.Pi/2*o.fixed) - o.peakFixed) * part)
	o.peakSlide += float64((float64(math.Pi/2*o.slide) - o.peakSlide) * part)
}
