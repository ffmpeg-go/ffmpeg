// The bands of the encoder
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

// band is a side path. It has a part with a variable gain ("fixed band") and a part with a filter that slides ("sliding band"). At
// each frequency, the output is approximately that of the part with the larger output ("action substitution").
type band struct {
	bandValues
	bandFilters
	attenuation float64           // The gain of the fixed band.
	variable    compander.Section // The filter for the difference between the two parts.

	fixedLevel, slideLevel control
	opposition             *opposition
}

// bandValues has the properties of a [band].
type bandValues struct {
	gain         float64
	fixed, slide float64 // The sensitivities of the control of the two parts.
	mainPortion  float64 // The part of the output of the fixed band that does not control the sliding band.

	fixedControl, slideControl float64 // The gains of the modulation control.
}

// bandFilters has the parts of a [band] that are different for high and low frequencies.
type bandFilters struct {
	input, output compander.Linear

	// These are the filters before the detectors of the fixed band. The first one is before the other two.
	weight, main, passband compander.Linear
	slideWeight            compander.Linear // The filter before the detector of the sliding band.
	passPortion            float64          // The part of the output of passband that does not control the sliding band.

	// move sets the variable filter for a control value. The gain at the start of its range is control/(1 + control).
	move func(filter *compander.Section, control float64)
}

// newHighBand returns a band for high frequencies.
//
// Parameters:
//   - v: the properties.
//   - m: the modulation control.
//   - unit: the control value for 1 V if the sensitivity is 1.
//   - rate: the sample rate.
func newHighBand(v bandValues, m *modulation, unit, rate float64) *band {
	const (
		slideStart = 352
		drain      = 2 // The last filter must not keep a constant voltage. The circuit does not have this frequency.
	)
	return newBand(v, bandFilters{
		input: compander.Cascade{highPass(800, rate), highPass(400, rate)},
		// This filter is the opposite of the second filter at the input.
		output: section(compander.NewSection(compander.Warp(400, rate), compander.Warp(drain, rate), 1)),
		weight: compander.Gain(1), main: compander.Gain(1), passband: highPass(1600, rate), passPortion: .2046,
		slideWeight: highPass(10000, rate),
		move:        func(filter *compander.Section, control float64) { filter.Slide(control, slideStart, 1, rate) },
	}, &m.high, [2]timing{{.015, .16, 4.4}, {.005, .08, 64}}, unit, rate)
}

// newLowBand returns a band for low frequencies. The parameters are the same as those of [newHighBand].
func newLowBand(v bandValues, m *modulation, unit, rate float64) *band {
	slideStart := compander.Warp(1400, rate)
	return newBand(v, bandFilters{
		input: compander.Gain(1), output: lowPass(800, rate),
		weight: compander.Cascade{lowPass(800, rate), lowPass(1600, rate)},
		main:   highPass(200, rate), passband: lowPass(400, rate), passPortion: .2798,
		slideWeight: lowPass(80, rate),
		move: func(filter *compander.Section, control float64) {
			filter.Set(0, slideStart/(1+control), control/(1+control))
		},
	}, &m.low, [2]timing{{.015, .3, 4.1}, {.0075, .15, 37}}, unit, rate)
}

// newBand returns a band.
//
// Parameters:
//   - v: the properties.
//   - filters: the filters.
//   - o: the levels of the modulation control.
//   - times: the properties of the control for the fixed band and for the sliding band.
//   - unit: the control value for 1 V if the sensitivity is 1.
//   - rate: the sample rate.
func newBand(v bandValues, filters bandFilters, o *opposition, times [2]timing, unit, rate float64) *band {
	b := &band{bandValues: v, bandFilters: filters, opposition: o}
	b.fixedLevel = newControl(v.fixed*unit, times[0], rate)
	b.slideLevel = newControl(v.slide*unit, times[1], rate)
	b.adjust()
	return b
}

// highPass returns a filter that decreases the level of the frequencies below the cutoff by 6 dB per octave.
//
// Parameters:
//   - cutoff: the frequency in Hz.
//   - rate: the sample rate.
func highPass(cutoff, rate float64) *compander.Section {
	return section(compander.NewSection(0, compander.Warp(cutoff, rate), 1))
}

// lowPass returns a filter that decreases the level of the frequencies above the cutoff by 6 dB per octave. The parameters are the
// same as those of [highPass].
func lowPass(cutoff, rate float64) *compander.Section {
	return section(compander.NewShelf(math.Inf(1), cutoff, rate))
}

// adjust sets the gain of the fixed band and the variable filter for the control values.
func (b *band) adjust() {
	c := b.fixedLevel.Value()
	c = float64(c * c)
	b.attenuation = 1 / (1 + float64(c*c))
	c = b.slideLevel.Value()
	b.move(&b.variable, float64(c*c))
}

// Ahead implements [compander.Linear].
func (b *band) Ahead() (gain, rest float64) {
	gain, rest = b.input.Ahead()
	variable, variableRest := b.variable.Ahead()
	// Refer to Next: the output is "input + variable(attenuation*input - input)".
	factor := 1 + float64(variable*(b.attenuation-1))
	out := line{factor * gain, float64(factor*rest) + variableRest}.through(b.output)
	return b.gain * out.gain, b.gain * out.rest
}

// Next implements [compander.Linear].
func (b *band) Next(in float64) float64 {
	in = b.input.Next(in)
	fixed := float64(in * b.attenuation)
	out := b.output.Next(in + b.variable.Next(fixed-in))

	o := b.opposition
	weighted := b.weight.Next(fixed)
	main, passband := b.main.Next(weighted), b.passband.Next(weighted)
	level := math.Abs(main)
	b.fixedLevel.next(
		level-float64(b.fixedControl*o.fixed), math.Abs(passband),
		level-float64(b.fixedControl*o.peakFixed), 0,
	)

	level = math.Abs(b.slideWeight.Next(out - float64(b.passPortion*passband) - float64(b.mainPortion*main)))
	b.slideLevel.next(
		level-float64(b.slideControl*o.slide), 0,
		level-float64(b.slideControl*o.peakSlide), b.fixedLevel.Sudden/2,
	)
	b.adjust()
	return b.gain * out
}
