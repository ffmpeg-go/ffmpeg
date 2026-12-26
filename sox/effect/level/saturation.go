// libSoX effect: Saturation
// Copyright (c) 2025 michael@briarproject.org
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or
// modify it under the terms of the GNU Lesser General Public
// License as published by the Free Software Foundation; either
// version 2.1 of the License, or (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the GNU
// Lesser General Public License for more details.

// Ported to Go from src/saturation.c in sox_ng 14.9.0.1.

package level

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/sox/effect"
)

func init() {
	effect.Register(&effect.Descriptor{Name: "saturation", Usage: "[type(tanh) [blend(1) [offset(0) [drive(1)|color(.5)|threshold(.5)]]]]",
		Gain: true, New: newSaturation})
}

// saturationMargin prevents clipping because of rounding errors.
const saturationMargin = 0.9999

// saturation is the effect "saturation", which distorts loud samples as tapes and tubes do.
type saturation struct {
	blend, offset float32
	curve         func(float32) float32
}

// tanh returns the hyperbolic tangent. It is faster than [math.Tanh], and the result has the accuracy of a float32.
//
// Parameters:
//   - x: the number.
func tanh(x float32) float32 {
	d := float64(x)
	switch {
	case math.Abs(d) < 1e-4:
		return float32(d - float64(d*d*d*(1./3)))
	case math.Abs(d) > 20:
		return float32(math.Copysign(1, d))
	}
	e := libm.FastExp(2 * d)
	return float32((e - 1) / (e + 1))
}

// newSaturation makes the effect "saturation".
func newSaturation(args []string) (effect.Effect, error) {
	kind := 0
	if len(args) > 0 {
		if found := effect.FindName(args[0], "tanh", "sqrt", "diode"); found >= 0 {
			kind, args = found, args[1:]
		}
	}
	a := effect.Arguments{List: args}
	s := saturation{blend: float32(a.Number("blend", 1, 0, 1)), offset: float32(a.Number("offset", 0, 0, 1))}
	switch kind {
	case 0:
		drive := float32(a.Number("drive", 1, 1, math.MaxFloat32))
		s.curve = func(d float32) float32 { return tanh(drive * d) }
	case 1:
		color := float32(a.Number("color", .5, 0, 1))
		s.curve = func(d float32) float32 {
			root := float32(math.Sqrt(math.Abs(float64(d))))
			return float32(float32(math.Copysign(float64(root), float64(d)))*color) + float32(d*root*(1-color))
		}
	case 2:
		threshold := float32(a.Number("threshold", .5, 0, 1))
		s.curve = func(d float32) float32 { return max(-threshold, min(threshold, d)) }
	}
	return s, a.Finish()
}

// Start implements [effect.Effect].
func (s saturation) Start(c *effect.Context) ([]effect.Processor, error) {
	center := s.curve(s.offset)
	shape := func(d float32) float32 { return s.curve(d+s.offset) - center }
	peak := max(float64(shape(1)), math.Abs(float64(shape(-1))))
	gain, dry := float32(saturationMargin/peak), 1-s.blend
	return effect.Together(effect.Map(func(in, out []int32) {
		for i, v := range in {
			d := effect.ToFloat32(v, &c.Clips)
			out[i] = effect.FromFloat32(float32(shape(d)*gain*s.blend)+float32(d*dry), &c.Clips)
		}
	})), nil
}
