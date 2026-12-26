// The stages of an encoder and a decoder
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

// Package compander has the parts of a noise reduction system for tapes. The encoder makes quiet sounds louder before the
// recording, and the decoder makes them quieter again. This also makes the noise of the tape quieter.
//
// The encoder adds the output of a side path to the sound. The side path controls its own gain or its own filter from its
// output. The decoder calculates the same side path, thus its output is the input of the encoder.
//
// The signals are voltages. A full scale sample has [FullScale] volts, and the reference level of the tape ("Dolby level") is
// 0.58 V. The effect "dolbyb" has the same levels.
package compander

// FullScale is the voltage of a full scale sample.
const FullScale = 2

// Stage is a part of an encoder and of its decoder.
type Stage interface {
	// Encode processes a sample in the encoder.
	Encode(in float64) float64

	// Decode calculates the input of Encode from its output. One stage must not do the two operations in turn.
	Decode(in float64) float64
}

// Equalizer is a stage with only a filter.
type Equalizer struct{ Linear }

// Encode implements [Stage].
func (e Equalizer) Encode(in float64) float64 { return e.Next(in) }

// Decode implements [Stage].
func (e Equalizer) Decode(in float64) float64 {
	gain, rest := e.Ahead()
	out := (in - rest) / gain
	e.Next(out)
	return out
}

// Side is a side path.
type Side interface {
	Linear

	// Limit returns the largest output. Two diodes in the circuit limit a sudden loud sound until the control operates.
	Limit() float64
}

// DualPath is a stage with a main path and a side path.
type DualPath struct {
	Main Linear // A filter in the main path, or nil.
	Side Side
}

// Encode implements [Stage].
func (d *DualPath) Encode(in float64) float64 {
	limit := d.Side.Limit()
	side := min(max(d.Side.Next(in), -limit), limit)
	if d.Main != nil {
		in = d.Main.Next(in)
	}
	return in + side
}

// Decode implements [Stage].
func (d *DualPath) Decode(in float64) float64 {
	gain, rest := 1., 0.
	if d.Main != nil {
		gain, rest = d.Main.Ahead()
	}
	sideGain, sideRest := d.Side.Ahead()
	limit := d.Side.Limit()

	out := (in - rest - sideRest) / (gain + sideGain)
	if side := float64(sideGain*out) + sideRest; side > limit {
		out = (in - rest - limit) / gain
	} else if side < -limit {
		out = (in - rest + limit) / gain
	}
	d.Side.Next(out)
	if d.Main != nil {
		d.Main.Next(out)
	}
	return out
}
