// a filter that makes the contrast larger
// Copyright (c) 2012 Jeremy Tran
// Copyright (c) 2001 Donald A. Graft
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from libavfilter/vf_histeq.c in FFmpeg 9.1.

package picture

import (
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "histeq", Description: "Apply global color histogram equalization.", Timeline: avfilter.GenericTimeline,
		Options: []string{"strength", "intensity", "antibanding"}, Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &histogramEqualizer{
				FormatFilter: pixels.NewFormatFilter(c, "argb rgba abgr bgra rgb24 bgr24"),
				strength:     int32(float32(float32(o.Float("strength", 0.2, 0, 1)) * 1000)),
				intensity:    int32(float32(float32(o.Float("intensity", 0.21, 0, 1)) * 1000)),
				smoothing:    o.NamedInt("antibanding", 0, 0, 2, map[string]int{"none": 0, "weak": 1, "strong": 2}),
			}, nil
		},
	})
}

// histogramEqualizer makes the differences larger between the brightness levels that many pixels have.
type histogramEqualizer struct {
	pixels.FormatFilter
	strength, intensity int32 // The options, multiplied by 1000.
	smoothing           int   // Hide the steps between the levels with noise. The value 1 is for weak noise, and 2 for strong noise.
}

// brightness returns the brightness of a color.
//
// Parameters:
//   - r, g, b: the color.
func brightness(r, g, b uint8) uint8 {
	return uint8((55*uint32(r) + 182*uint32(g) + 19*uint32(b)) >> 8)
}

// levels returns the new brightness for each brightness.
//
// Parameters:
//   - histogram: the number of pixels for each brightness.
//   - count: the number of all pixels.
func (h *histogramEqualizer) levels(histogram *[256]int32, count int) (levels [256]int32) {
	sum := int32(0)
	for i, n := range histogram {
		sum += n
		// FFmpeg multiplies the strength by 1000, but this formula is for a maximum of 255.
		levels[i] = h.strength*(sum*h.intensity/int32(count))/255 + (255-h.strength)*int32(i)/255
	}
	return levels
}

// FilterFrame implements [avfilter.FrameFilter].
func (h *histogramEqualizer) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Edit(h.Context, frame, func(frame *avutil.Frame) {
		d := frame.PixelFormat.Descriptor()
		r, g, b, step := d.Component[0].Offset, d.Component[1].Offset, d.Component[2].Offset, d.Component[0].Step
		alpha := -1
		if d.Components == 4 {
			alpha = d.Component[3].Offset
		}
		rows := pixels.PlaneRows(frame)[0]
		var histogram [256]int32
		for y := range frame.Height {
			for row := rows.Row(y); len(row) >= step; row = row[step:] {
				histogram[brightness(row[r], row[g], row[b])]++
			}
		}
		levels := h.levels(&histogram, frame.Width*frame.Height)
		random := uint32(739187)
		for y := range frame.Height {
			for row := rows.Row(y); len(row) >= step; row = row[step:] {
				pixel := row[:step]
				old := brightness(pixel[r], pixel[g], pixel[b])
				if old == 0 {
					clear(pixel)
					continue
				}
				if alpha >= 0 {
					pixel[alpha] = old // FFmpeg keeps the brightness here.
				}
				level := levels[old]
				if h.smoothing != 0 {
					level = h.smooth(&levels, old, &random)
				}
				high := int32(max(pixel[r], pixel[g], pixel[b]))
				for _, i := range [3]int{r, g, b} {
					if high*level/int32(old) > 255 {
						pixel[i] = uint8(uint32(pixel[i]) * 255 / uint32(high))
					} else {
						pixel[i] = uint8(uint32(pixel[i]) * uint32(level) / uint32(old))
					}
				}
			}
		}
	})
}

// smooth returns a random level between the levels for the brightness values below and above.
//
// Parameters:
//   - levels: the new brightness for each brightness.
//   - old: the brightness of the pixel. It is not 0.
//   - random: the state of the random generator.
func (h *histogramEqualizer) smooth(levels *[256]int32, old uint8, random *uint32) int32 {
	const modulus = 714025
	level := levels[old]
	low, high := levels[old-1], level
	if old < 255 {
		high = levels[old+1]
	}
	if h.smoothing == 1 {
		low, high = (level+low)/2, (level+high)/2
	}
	if low == high {
		return level
	}
	*random = (*random*4096 + 150889) % modulus
	return low + int32(uint32(high-low+1)**random/modulus)
}
