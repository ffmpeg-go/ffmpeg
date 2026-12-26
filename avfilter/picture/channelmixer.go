// filter that mixes the color channels
// Copyright (c) 2013 Paul B Mahol
// Copyright (c) 2021 Paul B Mahol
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

// Ported to Go from libavfilter/vf_colorchannelmixer.c, libavfilter/colorchannelmixer_template.c and libavfilter/preserve_color.h in FFmpeg 9.1.

package picture

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// These are the names of the RGB formats that several filters support.
const (
	packedRGB  = "rgb24 bgr24 rgba bgra argb abgr 0rgb 0bgr rgb0 bgr0 rgb48 bgr48 rgba64 bgra64 "
	planarRGB  = "gbrp gbrap gbrp9 gbrp10 gbrap10 gbrp12 gbrap12 gbrp14 gbrp16 gbrap16 "
	rgbFormats = packedRGB + planarRGB
)

func init() {
	const channels = "rgba"
	names := []string{}
	for _, to := range channels {
		for _, from := range channels {
			names = append(names, string([]rune{to, from}))
		}
	}
	avfilter.Register(&avfilter.Descriptor{
		Name: "colorchannelmixer", Description: "Adjust colors by mixing color channels.", Options: append(names[:16:16], "pc", "pa"),
		Commands: avfilter.AllOptions,
		Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			m := &channelMixer{context: c}
			for i, name := range names {
				initial := 0.0
				if i%5 == 0 {
					initial = 1
				}
				m.gains[i/4][i%4] = o.Float(name, initial, -2, 2)
			}
			m.measure = avutil.Choice(o, "pc", measureNone, measureNames)
			m.amount = float32(o.Float("pa", 0, 0, 1))
			return m, nil
		},
	})
}

// channelMixer calculates each channel from the sum of all channels.
type channelMixer struct {
	context *avfilter.Context
	gains   [4][4]float64 // The first index is the output, and the second one is the input. The order is RGBA.
	tables  [4][4][]int32 // The product for each value of an input.
	measure measure       // The lightness that must stay the same.
	amount  float32       // The part of the correction for the lightness.
}

// Negotiate implements [avfilter.Negotiator].
func (m *channelMixer) Negotiate() error {
	m.context.SetCommon(avfilter.Formats{
		PixelFormats: avfilter.NewList(avfilter.PixelFormatsByName(rgbFormats + "gbrpf32 gbrapf32")...),
	})
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (m *channelMixer) ConfigureInput(in *avfilter.Link) error {
	depth := in.PixelFormat.Descriptor().Component[0].Depth
	if depth == 32 {
		return nil
	}
	for i, gains := range m.gains {
		for j, gain := range gains {
			table := make([]int32, 1<<depth)
			for v := range table {
				table[v] = int32(math.RoundToEven(float64(v) * gain))
			}
			m.tables[i][j] = table
		}
	}
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (m *channelMixer) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Edit(m.context, frame, func(frame *avutil.Frame) {
		switch depth := in.PixelFormat.Descriptor().Component[0].Depth; {
		case depth == 32:
			m.mixFloats(frame)
		case depth > 8:
			mixChannels[uint16](m, frame)
		default:
			mixChannels[uint8](m, frame)
		}
	})
}

// mixChannels mixes the channels of a picture with integers.
//
// Parameters:
//   - m: the filter.
//   - frame: the picture.
func mixChannels[T uint8 | uint16](m *channelMixer, frame *avutil.Frame) {
	limit := int32(1)<<frame.PixelFormat.Descriptor().Component[0].Depth - 1
	eachRGBRow(frame, func(row rgbRow[T]) {
		for i := 0; i < len(row.r); i += row.step {
			in := [4]int32{int32(row.r[i]) & limit, int32(row.g[i]) & limit, int32(row.b[i]) & limit}
			if row.a != nil {
				in[3] = int32(row.a[i]) & limit
			}
			sum := func(t *[4][]int32) int32 { return t[0][in[0]] + t[1][in[1]] + t[2][in[2]] + t[3][in[3]] }
			r, g, b := sum(&m.tables[0]), sum(&m.tables[1]), sum(&m.tables[2])
			if m.measure != measureNone {
				before := [3]float32{float32(in[0]), float32(in[1]), float32(in[2])}
				after := [3]float32{float32(r), float32(g), float32(b)}
				clipped := after
				for j, v := range clipped {
					clipped[j] = min(max(v, 0), float32(limit))
				}
				after = m.preserve(before, after, clipped, float32(limit))
				r, g, b = roundEven(after[0]), roundEven(after[1]), roundEven(after[2])
			}
			row.r[i] = T(min(max(r, 0), limit))
			row.g[i] = T(min(max(g, 0), limit))
			row.b[i] = T(min(max(b, 0), limit))
			if row.a != nil {
				row.a[i] = T(min(max(sum(&m.tables[3]), 0), limit))
			}
		}
	})
}

// mixFloats mixes the channels of a picture with floating-point numbers.
//
// Parameters:
//   - frame: the picture.
func (m *channelMixer) mixFloats(frame *avutil.Frame) {
	eachRGBRow(frame, func(row rgbRow[float32]) {
		for i := 0; i < len(row.r); i += row.step {
			before := [3]float32{row.r[i], row.g[i], row.b[i]}
			alpha := 0.0
			if row.a != nil {
				alpha = float64(row.a[i])
			}
			sum := func(gains *[4]float64) float32 {
				colors := float64(gains[0]*float64(before[0])) + float64(gains[1]*float64(before[1])) + float64(gains[2]*float64(before[2]))
				return float32(colors + float64(gains[3]*alpha))
			}
			after := [3]float32{sum(&m.gains[0]), sum(&m.gains[1]), sum(&m.gains[2])}
			if m.measure != measureNone {
				after = m.preserve(before, after, after, 1)
			}
			row.r[i], row.g[i], row.b[i] = after[0], after[1], after[2]
			if row.a != nil {
				row.a[i] = sum(&m.gains[3])
			}
		}
	})
}

// preserve corrects a color, so that its lightness is almost the same as before.
//
// Parameters:
//   - before: the input color.
//   - after: the output color.
//   - clipped: the output color in the permitted range.
//   - limit: the largest value.
func (m *channelMixer) preserve(before, after, clipped [3]float32, limit float32) [3]float32 {
	in, out := m.measure.of(before, limit), m.measure.of(after, limit)
	if out <= 0 {
		out = 1 / (limit * 2)
	}
	for i, v := range after {
		corrected := float32(clipped[i] * (in / out))
		after[i] = v + float32((corrected-v)*m.amount)
	}
	return after
}

// measure is a method to calculate the lightness of a color.
type measure int

const (
	measureNone measure = iota
	measureLuminance
	measureMaximum
	measureAverage
	measureSum
	measureNorm
	measurePower
)

// measureNames has the names in the options.
var measureNames = map[string]measure{
	"none": measureNone, "lum": measureLuminance, "max": measureMaximum, "avg": measureAverage, "sum": measureSum,
	"nrm": measureNorm, "pwr": measurePower,
}

// of returns the lightness of a color.
//
// Parameters:
//   - c: the color.
//   - limit: the largest value of a channel.
func (m measure) of(c [3]float32, limit float32) float32 {
	r, g, b := c[0], c[1], c[2]
	switch m {
	case measureLuminance:
		return max(r, g, b) + min(r, g, b)
	case measureMaximum:
		return max(r, g, b)
	case measureAverage:
		return (r + g + b + 1) / 3
	case measureNorm:
		r, g, b = r/limit, g/limit, b/limit
		return float32(math.Sqrt(float64(float32(r*r) + float32(g*g) + float32(b*b))))
	case measurePower:
		r, g, b = r/limit, g/limit, b/limit
		return float32(math.Cbrt(float64(float32(r*r*r) + float32(g*g*g) + float32(b*b*b))))
	}
	return r + g + b
}
