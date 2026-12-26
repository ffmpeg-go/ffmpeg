// The noise reduction system Dolby A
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

// Package typea has the effect "dolbya", which adds or removes the noise reduction of the type Dolby A.
//
// It is not a port, because there is no open C version. It calculates the circuit of the original module "Cat. No. 22" from its
// drawing. The file DETAILS.md of the module has the sources.
package typea

import "github.com/avsuite-go/ffmpeg/sox/dolby/internal/compander"

func init() { compander.Register("dolbya", System) }

// System returns the stage of the encoder. Four side paths make quiet sounds in four bands louder. A loud sound stops this only in
// its band.
//
// Parameters:
//   - rate: the sample rate.
//   - threshold: a factor for the sensitivity.
func System(rate, threshold float64) []compander.Stage {
	low := func() compander.Linear { return compander.NewLowPass(compander.Warp(80.8, rate), .73) }
	high := func() compander.Linear { return compander.NewHighPass(compander.Warp(2977, rate), .70) }

	// The gain of band 2. With it, the module makes a quiet sound 10 dB louder. The other gains are the ratios between the resistor
	// of band 2 (11.3 kilohms) and those of the other bands.
	const middle = 2.21
	scale := .3 / compander.Reference * threshold // The reference level is 0.3 V in the module.
	stage := &compander.DualPath{
		Sides: []compander.Side{
			newLimiter(low(), middle*11.3/11, scale, 1, rate),
			newLimiter(compander.Remainder{low(), high()}, middle, scale, 1, rate),
			newLimiter(high(), middle*11.3/8.87, scale, 2, rate),
		},
		// D531 and D532 limit the sum at two times the limit of band 2.
		Limit: 2 * diode / amplifier * middle / scale,
	}
	if cutoff := 9582.; cutoff < rate/2 {
		top := compander.NewHighPass(compander.Warp(cutoff, rate), .795)
		stage.Sides = append(stage.Sides, newLimiter(top, middle*11.3/9.53, scale, 2, rate))
	}
	return []compander.Stage{stage}
}
