// contrast adaptive sharpening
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

// Ported to Go from libavfilter/vf_cas.c in FFmpeg 9.1.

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
		Name: "cas", Description: "Contrast Adaptive Sharpen.", Options: []string{"strength", "planes"},
		Commands: avfilter.AllOptions,
		Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			strength := float32(o.Float("strength", 0, 0, 1))
			const weakest, strongest = float32(16), float32(4.01)
			return &adaptiveSharpen{
				planeFilter: planeFilter{pixels.NewFormatFilter(c, blurFormats), o.Int("planes", 7, 0, 15)},
				divisor:     -(weakest + float32((strongest-weakest)*strength)),
			}, nil
		},
	})
}

// adaptiveSharpen makes a picture sharper. The effect is small where the contrast is large.
type adaptiveSharpen struct {
	planeFilter
	divisor float32
}

// FilterFrame implements [avfilter.FrameFilter].
func (s *adaptiveSharpen) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Replace(s.Context, frame, func(out *avutil.Frame) {
		limit := 1<<frame.PixelFormat.Descriptor().Component[0].Depth - 1
		s.each(frame, func(plane int) {
			neighborhood{across: 1, down: 1, repeat: true, columns: true}.each(out, frame, plane, func(dst []uint16, rows [][]uint16) {
				sharpenRow.Best(dst, (*[3][]uint16)(rows), s.divisor, limit)
			})
		})
	})
}

// sharpenRow has the versions of the function that calculates a row.
var sharpenRow = kernel.New(sharpenPlain)

// sharpenPlain calculates a row.
//
// Parameters:
//   - dst: receives the values.
//   - rows: the rows above, at and below the values. Each one has one more value at each end.
//   - divisor: a negative number. If it is near zero, the effect is large.
//   - limit: the largest value.
func sharpenPlain(dst []uint16, rows *[3][]uint16, divisor float32, limit int) {
	size := len(dst) + 2
	above, center, below := rows[0][:size], rows[1][:size], rows[2][:size]
	for x := range dst {
		// The values in the shape of a plus sign have a larger effect than the values at the corners.
		near := [4]int{int(above[x+1]), int(center[x]), int(center[x+2]), int(below[x+1])}
		v := int(center[x+1])
		low, high := min(v, near[0], near[1], near[2], near[3]), max(v, near[0], near[1], near[2], near[3])
		low += min(low, int(above[x]), int(above[x+2]), int(below[x]), int(below[x+2]))
		high += max(high, int(above[x]), int(above[x+2]), int(below[x]), int(below[x+2]))
		// If all values are zero, the result must also be zero.
		amount := min(max(float32(min(low, 2*limit+1-high))/float32(max(high, 1)), 0), 1)
		weight := float32(math.Sqrt(float64(amount))) / divisor
		sum := float32(float32(near[0]+near[1]+near[2]+near[3])*weight) + float32(v)
		dst[x] = uint16(min(max(int(sum/(1+float32(4*weight))), 0), limit))
	}
}
