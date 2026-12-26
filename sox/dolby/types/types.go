// The noise reduction system Dolby S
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

// Package types has the effect "dolbys", which adds or removes the noise reduction of the type Dolby S.
//
// It is not a port, because there is no open C version. It calculates the equations of the US patent 5185806. The file DETAILS.md
// of the module has the sources.
package types

import (
	"math"

	"github.com/avsuite-go/ffmpeg/sox/dolby/internal/compander"
)

func init() { compander.Register("dolbys", System) }

// The gains that the patent does not give. With them, the encoder agrees with the published curves of its response.
const (
	mainGain = .841 // The gain of the main path of the high-level stage.
	lowGain  = 1.849
	portion  = .385 // The part of the output of the fixed band that does not control the sliding band.

	highSense = 1 // The gains before the detectors of the fixed bands.
	quietGain = 1.214
	lowSense  = 1.130

	highFixed  = .0039 // The gains of the modulation control.
	quietFixed = .0101
	quietSlide = .0153
	lowFixed   = .0189
)

// System returns the stages of the encoder. The first stage operates on loud sounds. It has a side path for high frequencies and
// one for low frequencies. The second stage operates on quiet sounds, only at high frequencies.
//
// Parameters:
//   - rate: the sample rate.
//   - threshold: a factor for the sensitivity.
func System(rate, threshold float64) []compander.Stage {
	// The patent compares the mean voltage of a signal without its sign with the RMS voltage at the reference level.
	unit := math.Pi / (2 * math.Sqrt2) / compander.Reference * threshold
	m := newModulation(rate)

	const skew, shape = 25000, math.Sqrt2 / 2
	loud := &compander.DualPath{
		Main: compander.Cascade{
			compander.Gain(mainGain),
			section(compander.NewSection(compander.Warp(60, rate), compander.Warp(150, rate), 1)),
			compander.NewNotch(skew, shape, 2*shape, rate),
		},
		Sides: []compander.Side{
			newHighBand(highBandValues{
				gain: 3.05, fixed: 200 * highSense, offset: 3.6, slide: 1610, weight: 8000, limit: 150, fixedControl: highFixed,
			}, section(compander.NewShelf(math.Inf(1), 12600, rate)), m, unit, rate),
			newLowBand(m, unit, rate),
		},
	}
	quiet := &compander.DualPath{
		Main: section(compander.NewShelf(17600, 6000, rate)),
		Sides: []compander.Side{
			newHighBand(highBandValues{
				gain: 3.4, fixed: 663 * quietGain, offset: 6, slide: 4900, weight: 6000, limit: 92, fixedControl: quietFixed,
				slideControl: quietSlide, speed: 2,
			}, newSkew(rate), m, unit, rate),
		},
	}
	return []compander.Stage{loud, quiet, m}
}

// section returns a filter on the heap.
//
// Parameters:
//   - s: the filter.
func section(s compander.Section) *compander.Section { return &s }

// newSkew returns the filter that decreases the highest frequencies in the side path of the second stage ("spectral skewing").
//
// Parameters:
//   - rate: the sample rate.
func newSkew(rate float64) compander.Linear {
	const cutoff, zero, quality = 13300, 48000, .88
	return compander.NewMatched(cutoff, .5/quality, func(u float64) float64 {
		return 1 + float64(u*(cutoff*cutoff)/(zero*zero))
	}, [2]float64{min(cutoff, .35*rate), rate / 2}, rate)
}
