// The noise reduction system Dolby SR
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

// Package typesr has the effect "dolbysr", which adds or removes the noise reduction of the type Dolby SR ("spectral recording").
//
// It is not a port, because there is no open C version. It calculates the block diagrams in the paper of R. Dolby, "The Spectral
// Recording Process", 1987. The file DETAILS.md of the module has the sources.
package typesr

import (
	"math"

	"github.com/avsuite-go/ffmpeg/sox/dolby/internal/compander"
)

func init() { compander.Register("dolbysr", System) }

// System returns the encoder as one stage. The modulation control in the stages for loud sounds uses the output of the stages for
// quieter sounds. Thus it is not possible to divide the encoder into stages that a decoder can reverse one after the other.
//
// Parameters:
//   - rate: the sample rate.
//   - threshold: a factor for the sensitivity.
func System(rate, threshold float64) []compander.Stage {
	return []compander.Stage{compander.Equalizer{Linear: newEncoder(rate, threshold)}}
}

// quietGain is the gain of the last amplifier for the quiet bands.
const quietGain = 1.31

// encoder has five bands. The names of their levels are those of the paper: the bands for a high level operate on loud sounds, and
// the band for a low level operates on the most quiet sounds.
type encoder struct {
	input compander.Linear // Decreases very low frequencies.
	skew  compander.Linear // Decreases very high frequencies before the bands.
	plain compander.Linear // The path without a band.

	loudHigh, loudLow     *band // High-level bands for high and for low frequencies.
	middleHigh, middleLow *band // Middle-level bands.
	quietHigh             *band // The low-level band. It has only high frequencies.

	main       compander.Linear // The filter of the last amplifier ("antisaturation"). It decreases high frequencies.
	modulation *modulation
}

// newEncoder returns the encoder. The gains and the sensitivities come from a calculation that brings the response as near as
// possible to the published curves.
//
// Parameters:
//   - rate: the sample rate.
//   - threshold: a factor for the sensitivity.
func newEncoder(rate, threshold float64) *encoder {
	// The frequencies of the filters in Hz come from the parts in the circuit of the module Cat. No. 300. One of its resistors has
	// a different value here, because the published curves of the encoder agree better with it.
	const rumble, zero, inputGain = 44.16, 10.62, .9806
	m := newModulation(rate)
	// The sensitivities are for the peak of a sine wave, compared with the reference level. The detectors calculate the mean.
	unit := math.Pi / (2 * math.Sqrt2) / compander.Reference * threshold
	return &encoder{
		input: compander.NewBiquad(
			compander.Warp(rumble, rate), .713, [3]float64{inputGain * square(zero/rumble), inputGain * 2 * zero / rumble, inputGain},
		),
		skew: newResonance(11122, .6734, 11122./48229+11122./159155, square(11122)/(48229*159155), rate),
		// The circuit has two paths without a band. This filter is approximately their sum.
		plain: newResonance(16020, .6021, .3904, .9509, rate),
		loudHigh: newHighBand(bandValues{
			gain: 1.234, fixed: 23.75, slide: 494, fixedControl: .01219, slideControl: .01381,
		}, m, unit, rate),
		loudLow: newLowBand(bandValues{
			gain: 1.234, fixed: 30.34, slide: 430, fixedControl: .03493, slideControl: .06261,
		}, m, unit, rate),
		middleHigh: newHighBand(bandValues{
			gain: 1.515, fixed: 98.52, slide: 4570, slideControl: .0139,
		}, m, unit, rate),
		middleLow: newLowBand(bandValues{
			gain: 1.515, fixed: 126, slide: 866, fixedControl: .009282, slideControl: .02832,
		}, m, unit, rate),
		quietHigh: newHighBand(bandValues{
			gain: 1.781, fixed: 155, slide: 20970, mainPortion: .8089, fixedControl: .07275, slideControl: .03855,
		}, m, unit, rate),
		main: compander.Cascade{
			compander.Gain(.6975), section(compander.NewShelf(3132, 2199, rate)), section(compander.NewShelf(352, 461.4, rate)),
		},
		modulation: m,
	}
}

// newResonance returns a filter that has the gain 1 at the frequency 0. It has two poles and two zeros.
//
// Parameters:
//   - frequency, damping: the frequency of the poles in Hz, and their damping.
//   - middle, high: the factors of the relative complex frequency and of its square in the numerator.
//   - rate: the sample rate.
func newResonance(frequency, damping, middle, high, rate float64) compander.Linear {
	return compander.NewMatched(frequency, damping, func(u float64) float64 {
		return square(1-float64(high*u)) + float64(middle*middle*u)
	}, [2]float64{min(frequency, .35*rate), rate / 2}, rate)
}

// square returns the square of a number.
func square(v float64) float64 { return float64(v * v) }

// section returns a filter on the heap.
//
// Parameters:
//   - s: the filter.
func section(s compander.Section) *compander.Section { return &s }

// Ahead implements [compander.Linear].
func (e *encoder) Ahead() (gain, rest float64) {
	input := line{1, 0}.through(e.input)
	skewed := input.through(e.skew)
	bands := skewed.through(e.loudHigh).plus(skewed.through(e.loudLow), 1)
	loud := skewed.plus(bands, 1)
	high, low := loud.through(e.middleHigh), loud.through(e.middleLow)
	quiet := low.plus(loud.plus(high, 1).plus(low, 1).through(e.quietHigh), 1)
	out := input.through(e.plain).plus(bands, 1).plus(high, 1).through(e.main).plus(quiet, quietGain)
	return out.gain, out.rest
}

// Next implements [compander.Linear].
func (e *encoder) Next(in float64) float64 {
	in = e.input.Next(in)
	skewed := e.skew.Next(in)
	bands := e.loudHigh.Next(skewed) + e.loudLow.Next(skewed)
	loud := skewed + bands
	high, low := e.middleHigh.Next(loud), e.middleLow.Next(loud)
	sum := loud + high + low
	quiet := low + e.quietHigh.Next(sum)
	e.modulation.next(sum)
	return e.main.Next(e.plain.Next(in)+bands+high) + float64(quietGain*quiet)
}

// line is a signal as a function of the next input of the encoder: "gain*input + rest".
type line struct{ gain, rest float64 }

// through returns the output of a filter for the signal.
//
// Parameters:
//   - filter: the filter.
func (l line) through(filter compander.Linear) line {
	gain, rest := filter.Ahead()
	return line{l.gain * gain, float64(l.rest*gain) + rest}
}

// plus returns the sum of two signals.
//
// Parameters:
//   - other: the second signal.
//   - factor: a factor for the second signal.
func (l line) plus(other line, factor float64) line {
	return line{l.gain + float64(factor*other.gain), l.rest + float64(factor*other.rest)}
}
