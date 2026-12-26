// filter that reduces the range of the brightness
// Copyright (c) 2017 Vittorio Giovara <vittorio.giovara@gmail.com>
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

// Ported to Go from libavfilter/vf_tonemap.c in FFmpeg 9.1.

package picture

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "tonemap", Description: "Conversion to/from different dynamic ranges.", Options: []string{"tonemap", "param", "desat", "peak"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			names := map[string]int{"none": 0, "linear": 1, "gamma": 2, "clip": 3, "reinhard": 4, "hable": 5, "mobius": 6}
			curve := o.NamedInt("tonemap", 0, 0, len(toneCurves)-1, names)
			parameter := o.Float("param", math.NaN(), 0x1p-1022, math.MaxFloat64)
			if math.IsNaN(parameter) {
				parameter = toneCurves[curve].parameter
			} else if curve == names["reinhard"] {
				parameter = (1 - parameter) / parameter
			}
			return &toneMap{
				FormatFilter: pixels.NewFormatFilter(c, planarFloatRGB), curve: toneCurves[curve].make, parameter: parameter,
				desaturation: o.Float("desat", 2, 0, math.MaxFloat64), peak: o.Float("peak", 0, 0, math.MaxFloat64),
			}, nil
		},
	})
}

// toneMap changes the brightness of a picture with linear light, thus bright parts stay in the range of the output.
type toneMap struct {
	pixels.FormatFilter
	curve        func(parameter, peak float64) toneCurve
	parameter    float64
	desaturation float64 // The luma where the filter starts to remove the color. A value of 0 keeps all colors.
	peak         float64 // The brightness of the brightest pixel, or 0 if it is not known.
}

// toneCurve returns the new brightness for a brightness. The value 1 is the usual white.
type toneCurve func(v float32) float32

// toneCurves are the curves and the default values of their parameter.
var toneCurves = []struct {
	parameter float64
	make      func(parameter, peak float64) toneCurve
}{
	{1, func(_, _ float64) toneCurve { return func(v float32) float32 { return v } }},
	{1, func(parameter, peak float64) toneCurve {
		return func(v float32) float32 { return float32(float64(v) * parameter / peak) }
	}},
	{float64(float32(1.8)), gammaTone},
	{1, func(parameter, _ float64) toneCurve {
		return func(v float32) float32 { return min(max(float32(float64(v)*parameter), 0), 1) }
	}},
	{1, func(parameter, peak float64) toneCurve {
		return func(v float32) float32 {
			return float32(float64(v) / (float64(v) + parameter) * (peak + parameter) / peak)
		}
	}},
	{1, func(_, peak float64) toneCurve {
		limit := filmic(float32(peak))
		return func(v float32) float32 { return filmic(v) / limit }
	}},
	{float64(float32(0.3)), mobiusTone},
}

// gammaTone makes a curve that is a power. The dark part is a straight line.
//
// Parameters:
//   - parameter: the inverse of the exponent.
//   - peak: the brightest input.
func gammaTone(parameter, peak float64) toneCurve {
	const start = float32(0.05)
	exponent := 1 / parameter
	line := libm.Pow(float64(start)/peak, exponent)
	return func(v float32) float32 {
		if v > start {
			return libm.Pow64To32(float64(v)/peak, exponent)
		}
		return float32(float64(v) * line / float64(start))
	}
}

// filmic is the curve of John Hable. It keeps the contrast of dark parts and of bright parts.
//
// Parameters:
//   - v: the brightness.
func filmic(v float32) float32 {
	var a, b, c, d, e, f float32 = 0.15, 0.50, 0.10, 0.20, 0.02, 0.30
	line := float32(v * a)
	return (float32(v*(line+float32(b*c)))+float32(d*e))/(float32(v*(line+b))+float32(d*f)) - e/f
}

// mobiusTone makes a curve that does not change the brightness below a limit.
//
// Parameters:
//   - parameter: the limit.
//   - peak: the brightest input.
func mobiusTone(parameter, peak float64) toneCurve {
	j := float32(parameter)
	square := float64(float32(j * j))
	a := float32(-square * (peak - 1) / (float64(float32(j*j)-float32(2*j)) + peak))
	b := float32((square - float64(float64(float32(2*j))*peak) + peak) / max(peak-1, 1e-6))
	scale := (float32(b*b) + float32(float32(2*b)*j) + float32(j*j)) / (b - a)
	return func(v float32) float32 {
		if v <= j {
			return v
		}
		return float32(scale*(v+a)) / (v + b)
	}
}

// FilterFrame implements [avfilter.FrameFilter].
func (t *toneMap) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	peak := t.peak
	if peak == 0 {
		peak = 10
		if frame.Color.Transfer == avutil.TransferSMPTE2084 {
			peak = 100
		}
	}
	switch frame.Color.Transfer {
	case avutil.TransferUnspecified:
		t.Context.Log("Untagged transfer, assuming linear light")
	case avutil.TransferLinear:
	default:
		t.Context.Log("Tonemapping works on linear light only")
	}
	weights, known := frame.Color.Space.LumaCoefficients()
	if t.desaturation > 0 && !known {
		t.Context.Log("The color space %v has no luma, desaturation is disabled", frame.Color.Space)
		t.desaturation = 0
	}
	curve := t.curve(t.parameter, peak)
	return pixels.Edit(t.Context, frame, func(frame *avutil.Frame) {
		if frame.Color.Transfer == avutil.TransferUnspecified {
			frame.Color.Transfer = avutil.TransferLinear
		}
		eachRGBRow(frame, func(row rgbRow[float32]) {
			for x, r := range row.r {
				g, b := row.g[x], row.b[x]
				if t.desaturation > 0 {
					luma := float32(float64(weights[0]*float64(r)) + float64(weights[1]*float64(g)) + float64(weights[2]*float64(b)))
					gray := float32(max(float64(luma)-t.desaturation, 1e-6) / max(float64(luma), 1e-6))
					mix := func(v float32) float32 { return float32(v*(1-gray)) + float32(luma*gray) }
					r, g, b = mix(r), mix(g), mix(b)
				}
				// The brightest color sets the factor for all colors, thus the hue does not change.
				brightness := float32(max(float64(max(r, g, b)), 1e-6))
				factor := curve(brightness) / brightness
				row.r[x], row.g[x], row.b[x] = r*factor, g*factor, b*factor
			}
		})
	})
}
