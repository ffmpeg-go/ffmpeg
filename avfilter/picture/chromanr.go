// Reduction of the noise in chroma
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

// Ported to Go from libavfilter/vf_chromanr.c in FFmpeg 9.1.

package picture

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "chromanr", Description: "Reduce chrominance noise.",
		Commands: avfilter.AllOptions,
		Options:  []string{"thres", "sizew", "sizeh", "stepw", "steph", "threy", "threu", "threv", "distance"},
		Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &chromaDenoiser{
				FormatFilter: pixels.NewFormatFilter(c, withoutFormats(pixels.YUVFormats8+"yuvj411p "+pixels.YUVFormats16+pixels.YUVAlphaFormats16, "yuv410p")),
				threshold:    float32(o.Float("thres", 30, 1, 200)),
				limits:       [3]float32{float32(o.Float("threy", 200, 1, 200)), float32(o.Float("threu", 200, 1, 200)), float32(o.Float("threv", 200, 1, 200))},
				width:        o.Int("sizew", 5, 1, 100), height: o.Int("sizeh", 5, 1, 100),
				stepX: o.Int("stepw", 1, 1, 50), stepY: o.Int("steph", 1, 1, 50),
				euclidean: o.NamedInt("distance", 0, 0, 1, map[string]int{"manhattan": 0, "euclidean": 1}) == 1,
			}, nil
		},
	})
}

// chromaDenoiser gives each pixel the mean chroma of the pixels near it that have a similar color.
type chromaDenoiser struct {
	pixels.FormatFilter
	threshold     float32    // The limit for the distance between two colors.
	limits        [3]float32 // The limits for the differences of each component.
	width, height int        // The number of pixels on each side.
	stepX, stepY  int
	euclidean     bool

	planes [3][]uint16 // The components in the resolution of chroma.
	sums   [3][]int32  // The number of similar pixels, and the sums of Cb and Cr.
}

// chromaLimits tells which colors are similar.
type chromaLimits struct {
	total     int32    // The limit for the distance.
	single    [3]int32 // The limits for the differences of luma, Cb and Cr.
	euclidean bool     // The distance is the length of the difference. If it is false, the distance is the sum of the differences.
}

// FilterFrame implements [avfilter.FrameFilter].
func (c *chromaDenoiser) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Replace(c.Context, frame, func(out *avutil.Frame) {
		if frame.PixelFormat.Descriptor().Component[0].Depth > 8 {
			denoiseChroma[uint16](c, out, frame)
		} else {
			denoiseChroma[uint8](c, out, frame)
		}
	})
}

// denoiseChroma calculates the chroma planes.
//
// Parameters:
//   - c: the filter.
//   - out: receives the planes.
//   - in: the input.
func denoiseChroma[T uint8 | uint16](c *chromaDenoiser, out, in *avutil.Frame) {
	d := in.PixelFormat.Descriptor()
	width, height := pixels.PlaneSize(in, 1)
	for i := range c.planes {
		c.planes[i] = c.planes[i][:0]
		c.sums[i] = make([]int32, width)
		for y := range height {
			if i > 0 {
				for _, v := range pixels.PlaneRow[T](in, i, y, width) {
					c.planes[i] = append(c.planes[i], uint16(v))
				}
				continue
			}
			row := pixels.PlaneRow[T](in, 0, y<<d.ChromaShiftY, in.Width)
			for x := 0; x < in.Width; x += 1 << d.ChromaShiftX {
				c.planes[0] = append(c.planes[0], uint16(row[x]))
			}
		}
	}
	unit := float32(int(1) << (d.Component[0].Depth - 8))
	s := chromaLimits{int32(c.threshold * unit), [3]int32{math.MaxInt32, math.MaxInt32, math.MaxInt32}, c.euclidean}
	if c.limits != [3]float32{200, 200, 200} {
		for i, limit := range c.limits {
			s.single[i] = int32(limit * unit)
		}
	}
	for y := range height {
		c.sumRow(&s, y, width, height)
		blue, red := pixels.PlaneRow[T](out, 1, y, width), pixels.PlaneRow[T](out, 2, y, width)
		for x, count := range c.sums[0] {
			blue[x], red[x] = T((c.sums[1][x]+count>>1)/count), T((c.sums[2][x]+count>>1)/count)
		}
	}
}

// sumRow adds the similar pixels for each pixel of a row.
//
// Parameters:
//   - s: tells which colors are similar.
//   - y: the index of the row.
//   - width, height: the size of the planes.
func (c *chromaDenoiser) sumRow(s *chromaLimits, y, width, height int) {
	view := func(row, x, count int) (rows [3][]uint16) {
		for i, plane := range c.planes {
			rows[i] = plane[row*width+x:][:count]
		}
		return rows
	}
	// The pixel itself is always a part of the result, in addition to its place in the neighborhood.
	for x := range width {
		c.sums[0][x], c.sums[1][x], c.sums[2][x] = 1, int32(c.planes[1][y*width+x]), int32(c.planes[2][y*width+x])
	}
	// add compares the pixels from first to last-1 with the pixels at a distance.
	add := func(row, first, last, distance int) {
		if last = min(last, width-distance); first >= last {
			return
		}
		center, near := view(y, first, last-first), view(row, first+distance, last-first)
		addNearChroma.Best(&[3][]int32{c.sums[0][first:last], c.sums[1][first:last], c.sums[2][first:last]}, &center, &near, s)
	}
	for row := max(y-c.height, 0); row <= min(y+c.height, height-1); row += c.stepY {
		if c.stepX == 1 {
			for distance := -c.width; distance <= c.width; distance++ {
				add(row, max(-distance, 0), width, distance)
			}
			continue
		}
		// Near the left border, the first neighbor is in column 0.
		for x := range min(c.width, width) {
			for distance := -x; distance <= c.width; distance += c.stepX {
				add(row, x, x+1, distance)
			}
		}
		for distance := -c.width; distance <= c.width; distance += c.stepX {
			add(row, c.width, width, distance)
		}
	}
}

// addNearChroma has the versions of the function that adds the similar pixels of a row.
var addNearChroma = kernel.New(addNearChromaPlain)

// addNearChromaPlain adds the neighbors that are similar to the pixels in a row.
//
// Parameters:
//   - sums: the number of neighbors, and the sums of Cb and Cr.
//   - center: the pixels.
//   - near: the neighbor for each pixel.
//   - s: tells which colors are similar.
func addNearChromaPlain(sums *[3][]int32, center, near *[3][]uint16, s *chromaLimits) {
	for x := range sums[0] {
		luma, blue, red := near[0][x], near[1][x], near[2][x]
		a := int32(distance(int(center[0][x]), int(luma)))
		b := int32(distance(int(center[1][x]), int(blue)))
		c := int32(distance(int(center[2][x]), int(red)))
		similar := a+b+c < s.total
		if s.euclidean {
			square := float32(int64(a)*int64(a) + int64(b)*int64(b) + int64(c)*int64(c))
			similar = float32(math.Sqrt(float64(square))) < float32(s.total)
		}
		if similar && a < s.single[0] && b < s.single[1] && c < s.single[2] {
			sums[0][x]++
			sums[1][x] += int32(blue)
			sums[2][x] += int32(red)
		}
	}
}
