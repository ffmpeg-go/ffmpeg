// filter that expands the range of the colors
// Copyright (c) 2017 Richard Ling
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

// Ported to Go from libavfilter/vf_normalize.c in FFmpeg 9.1.

package picture

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "normalize", Description: "Normalize RGB video.", Options: []string{"blackpt", "whitept", "smoothing", "independence", "strength"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.InternalTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			n := &normalizer{
				FormatFilter: pixels.NewFormatFilter(c, rgbFormats+"0rgb rgb0 0bgr bgr0"), size: o.Int("smoothing", 0, 0, math.MaxInt32/8) + 1,
				independence: float32(o.Float("independence", 1, 0, 1)), strength: float32(o.Float("strength", 1, 0, 1)),
			}
			n.black = avutil.Option(o, "blackpt", [4]uint8{}, avutil.ParseColor)
			n.white = avutil.Option(o, "whitept", [4]uint8{255, 255, 255, 255}, avutil.ParseColor)
			return n, nil
		},
	})
}

// normalizer finds the smallest and the largest value of each color, and changes them to the values of two given colors.
type normalizer struct {
	pixels.FormatFilter
	black, white [4]uint8 // The colors for the smallest and for the largest values.
	size         int      // The number of frames for the mean range.
	independence float32  // The importance of the range of one color. The remaining part is for the range of all colors.
	strength     float32  // The importance of the new values. The remaining part is for the values of the input.
	low, high    [3]movingMean
}

// movingMean calculates the mean value of the last numbers.
type movingMean struct {
	values []int
	next   int // The position of the oldest value.
	sum    int
}

// add returns the mean value after the addition of a number.
//
// Parameters:
//   - v: the number.
//   - size: the number of values that the mean value includes.
func (m *movingMean) add(v, size int) float32 {
	if len(m.values) < size {
		m.values = append(m.values, v)
	} else {
		m.sum -= m.values[m.next]
		m.values[m.next] = v
		m.next = (m.next + 1) % size
	}
	m.sum += v
	return float32(m.sum) / float32(len(m.values))
}

// FilterFrame implements [avfilter.FrameFilter].
func (n *normalizer) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	depth := frame.PixelFormat.Descriptor().Component[0].Depth
	limit := 1<<depth - 1
	find := extremes[uint8]
	if depth > 8 {
		find = extremes[uint16]
	}

	// The ranges must include each frame, also when the filter is off.
	var lows, highs, meanLows, meanHighs [3]float32
	for i := range lows {
		lows[i], highs[i] = find(frame, i, float32(limit))
		meanLows[i], meanHighs[i] = n.low[i].add(int(lows[i]), n.size), n.high[i].add(int(highs[i]), n.size)
	}
	if n.Context.Disabled {
		return n.Context.Outputs[0].Push(frame)
	}
	allLow, allHigh := min(meanLows[0], meanLows[1], meanLows[2]), max(meanHighs[0], meanHighs[1], meanHighs[2])
	mix := func(a, b, part float32) float32 { return float32(a*part) + float32(b*(1-part)) }
	var tables [4]*pixels.Table
	for i := range lows {
		low, high := mix(meanLows[i], allLow, n.independence), mix(meanHighs[i], allHigh, n.independence)
		start := mix(scaleColor(n.black[i], depth), lows[i], n.strength)
		end := mix(scaleColor(n.white[i], depth), highs[i], n.strength)
		scale := (end - start) / (high - low)
		tables[i] = pixels.NewTable(depth, func(v int) int {
			if low == high {
				return int(start)
			}
			return min(max(int(pixels.ToInt32(float64(float32((float32(v)-low)*scale)+start+0.5))), 0), limit)
		})
	}
	return pixels.Edit(n.Context, frame, func(frame *avutil.Frame) { pixels.ApplyTables(frame, tables) })
}

// scaleColor converts a part of a color to a larger depth. As in FFmpeg, the result can be larger than the largest value.
//
// Parameters:
//   - v: the value with 8 bits.
//   - depth: the number of bits in the result.
func scaleColor(v uint8, depth int) float32 {
	scale := 1 << (depth - 8)
	return float32(int(v)*scale + int(v)&scale)
}
