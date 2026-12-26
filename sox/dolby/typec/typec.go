// The noise reduction system Dolby C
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

// Package typec has the effect "dolbyc", which adds or removes the noise reduction of the type Dolby C.
//
// It is not a port, because there is no open C version. It uses the published structure of the system, and the properties of the
// filters give the response in the data sheets of two integrated circuits. The file DETAILS.md of the module has the sources.
package typec

import "github.com/avsuite-go/ffmpeg/sox/dolby/internal/compander"

func init() { compander.Register("dolbyc", System) }

// System returns the stages of the encoder. Each of the two stages with a sliding filter makes quiet sounds 10 dB louder. The
// first one operates at a higher level than the second one.
//
// Parameters:
//   - rate: the sample rate.
//   - threshold: a factor for the sensitivity.
func System(rate, threshold float64) []compander.Stage {
	stage := func(gain, sense, limit float64) []compander.Side {
		return []compander.Side{compander.NewSlidingBand(compander.SlidingBandValues{
			Fixed: 181, Shunt: 146, Idle: 301, Slope: 170000, Weight: 577,
			Gain: gain, Sense: sense * threshold, Limit: limit / threshold,
		}, rate)}
	}
	// The antisaturation filter decreases loud high frequencies, which a tape cannot keep.
	pole, zero := compander.Warp(2400, rate), compander.Warp(3400, rate)
	antisaturation := compander.NewSection(zero, pole, pole/zero)
	return []compander.Stage{
		// This filter ("spectral skewing") decreases the frequencies for which a tape is not accurate. The error of the tape then
		// has less effect on the control of the decoder.
		compander.Equalizer{Linear: compander.NewNotch(20600, .16, .636, rate)},
		&compander.DualPath{Sides: stage(2.9, 6.2, .6)},
		&compander.DualPath{Main: &antisaturation, Sides: stage(2.19, 21.8, .17)},
	}
}
