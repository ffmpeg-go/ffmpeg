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

import "math"

// FullScale is the voltage of a full scale sample.
const FullScale = 2

// Reference is the RMS voltage of a sine wave at the reference level of the tape.
const Reference = .58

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

// DualPath is a stage with a main path and one or more side paths.
type DualPath struct {
	Main  Linear // A filter in the main path, or nil.
	Sides []Side
	Limit float64 // The largest sum of the outputs of the side paths, or 0 if there is no such limit.

	ahead []branch // The side paths for the next sample. This is a field only to prevent allocations.
}

// branch is a side path for one sample. Its output is "gain*input + rest", between -limit and limit.
type branch struct{ gain, rest, limit float64 }

// clip limits a value to the range from -limit to limit.
func clip(v, limit float64) float64 { return min(max(v, -limit), limit) }

// limit returns the largest sum of the outputs of the side paths.
func (d *DualPath) limit() float64 {
	if d.Limit == 0 {
		return math.MaxFloat64
	}
	return d.Limit
}

// Encode implements [Stage].
func (d *DualPath) Encode(in float64) float64 {
	sum := 0.
	for _, side := range d.Sides {
		limit := side.Limit()
		sum += clip(side.Next(in), limit)
	}
	if d.Main != nil {
		in = d.Main.Next(in)
	}
	return in + clip(sum, d.limit())
}

// Decode implements [Stage].
func (d *DualPath) Decode(in float64) float64 {
	gain, rest := 1., 0.
	if d.Main != nil {
		gain, rest = d.Main.Ahead()
	}
	var out float64
	if len(d.Sides) == 1 {
		side := d.Sides[0]
		g, r := side.Ahead()
		out = branch{g, r, min(side.Limit(), d.limit())}.solve(gain, in-rest)
	} else {
		d.ahead = d.ahead[:0]
		for _, side := range d.Sides {
			g, r := side.Ahead()
			d.ahead = append(d.ahead, branch{g, r, side.Limit()})
		}
		out = d.solve(gain, in-rest)
	}
	for _, side := range d.Sides {
		side.Next(out)
	}
	if d.Main != nil {
		d.Main.Next(out)
	}
	return out
}

// solve finds the input of the encoder for which "gain*input", plus the outputs of the side paths, is equal to a value.
//
// Parameters:
//   - gain: the gain of the main path.
//   - want: the value.
func (d *DualPath) solve(gain, want float64) float64 {
	// Usually no side path is at its limit.
	sum := branch{limit: d.limit()}
	for _, side := range d.ahead {
		sum.gain += side.gain
		sum.rest += side.rest
	}
	x := sum.solve(gain, want)
	if !d.limited(x) {
		return x
	}

	// The sum is a line with a bend at each input for which a side path gets to its limit. It never decreases. Thus, find the two
	// bends on the two sides of the result.
	low, high := math.Inf(-1), math.Inf(1)
	for _, side := range d.ahead {
		for _, limit := range [2]float64{-side.limit, side.limit} {
			if side.gain == 0 {
				continue
			}
			if bend := (limit - side.rest) / side.gain; float64(gain*bend)+clip(d.sum(bend), sum.limit) <= want {
				low = max(low, bend)
			} else {
				high = min(high, bend)
			}
		}
	}

	// Between the bends, each side path is always at its limit or never.
	middle := low + float64((high-low)/2)
	if math.IsInf(low, 0) {
		middle = high - 1
	} else if math.IsInf(high, 0) {
		middle = low + 1
	}
	sum.gain, sum.rest = 0, 0
	for _, side := range d.ahead {
		if v := float64(side.gain*middle) + side.rest; math.Abs(v) <= side.limit {
			sum.gain += side.gain
			sum.rest += side.rest
		} else {
			sum.rest += clip(v, side.limit)
		}
	}
	return sum.solve(gain, want)
}

// limited tells if a side path is at its limit.
//
// Parameters:
//   - in: the input of the side paths.
func (d *DualPath) limited(in float64) bool {
	for _, side := range d.ahead {
		if math.Abs(float64(side.gain*in)+side.rest) > side.limit {
			return true
		}
	}
	return false
}

// sum returns the sum of the outputs of the side paths.
//
// Parameters:
//   - in: the input of the side paths.
func (d *DualPath) sum(in float64) float64 {
	sum := 0.
	for _, side := range d.ahead {
		sum += clip(float64(side.gain*in)+side.rest, side.limit)
	}
	return sum
}

// solve finds the input for which "gain*input", plus the output of the side path, is equal to a value.
//
// Parameters:
//   - gain: the gain of the main path.
//   - want: the value.
func (b branch) solve(gain, want float64) float64 {
	x := (want - b.rest) / (gain + b.gain)
	if v := float64(b.gain*x) + b.rest; v > b.limit {
		return (want - b.limit) / gain
	} else if v < -b.limit {
		return (want + b.limit) / gain
	}
	return x
}
