// The filter multiply.
// Copyright (c) 2022 Paul B Mahol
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

// Ported to Go from libavfilter/vf_multiply.c in FFmpeg 9.1.

package picture

import (
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "multiply", Description: "Multiply first video stream with second video stream.", Options: []string{"scale", "offset", "planes"},
		Commands: avfilter.AllOptions,
		Inputs:   []avfilter.Pad{{Name: "source", Type: avutil.MediaVideo}, {Name: "factor", Type: avutil.MediaVideo}},
		Outputs:  avfilter.VideoPads, Timeline: avfilter.InternalTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			scale, offset := float32(o.Float("scale", 1, 0, 9)), float32(o.Float("offset", 0.5, -1, 1))
			return &planeCombiner{
				FormatFilter: pixels.NewFormatFilter(c, "gbrpf32 gbrapf32"), planes: o.Int("planes", 15, 0, 15), after: avfilter.ExtensionInfinity, unchanged: 1,
				combine: func(int) rowCombiner {
					return func(dst []byte, inputs [][]byte) {
						multiplyRow(avutil.View[float32](dst), avutil.View[float32](inputs[0]), avutil.View[float32](inputs[1]), scale, offset)
					}
				},
			}, nil
		},
	})
}

// multiplyRow multiplies each value with a factor from a second row.
//
// Parameters:
//   - dst: receives the values.
//   - src: the values.
//   - factors: the second row.
//   - scale, offset: the function adds the offset to each factor and then multiplies the factor with the scale.
func multiplyRow(dst, src, factors []float32, scale, offset float32) {
	src, factors = src[:len(dst)], factors[:len(dst)]
	for x := range dst {
		dst[x] = src[x] * ((factors[x] + offset) * scale)
	}
}
