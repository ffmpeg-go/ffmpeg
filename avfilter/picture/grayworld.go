// correct the white balance
// Copyright (c) 2021 Paul Buxton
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

// Ported to Go from libavfilter/vf_grayworld.c in FFmpeg 9.1.

package picture

import (
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "grayworld", Description: "Adjust white balance using LAB gray world algorithm",
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, _ *avutil.Options) (avfilter.Filter, error) {
			return &grayWorld{FormatFilter: pixels.NewFormatFilter(c, planarFloatRGB)}, nil
		},
	})
}

// grayWorld removes the average color of a picture. It uses logarithms of a color space that is similar to the
// responses of the eye.
type grayWorld struct {
	pixels.FormatFilter
	labs [][3]float32 // The converted picture.
}

// colorMatrix converts a color to a different color space.
type colorMatrix [3][3]float32

// These matrices convert between RGB, the responses of the eye (LMS), and the lightness with two colors (LAB).
var (
	fromLMSToLAB = colorMatrix{{0.5774, 0.5774, 0.5774}, {0.40825, 0.40825, -0.816458}, {0.707, -0.707, 0}}
	fromLABToLMS = colorMatrix{{0.57735, 0.40825, 0.707}, {0.57735, 0.40825, -0.707}, {0.57735, -0.8165, 0}}
	fromRGBToLMS = colorMatrix{{0.3811, 0.5783, 0.0402}, {0.1967, 0.7244, 0.0782}, {0.0241, 0.1288, 0.8444}}
	fromLMSToRGB = colorMatrix{{4.4679, -3.5873, 0.1193}, {-1.2186, 2.3809, -0.1624}, {0.0497, -0.2439, 1.2045}}
)

// convert returns a color in the other color space.
//
// Parameters:
//   - c: the color.
func (m *colorMatrix) convert(c [3]float32) [3]float32 {
	x, y, z := c[0], c[1], c[2]
	return [3]float32{
		float32(m[0][0]*x) + float32(m[0][1]*y) + float32(m[0][2]*z),
		float32(m[1][0]*x) + float32(m[1][1]*y) + float32(m[1][2]*z),
		float32(m[2][0]*x) + float32(m[2][1]*y) + float32(m[2][2]*z),
	}
}

// FilterFrame implements [avfilter.FrameFilter].
func (g *grayWorld) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	switch frame.Color.Transfer {
	case avutil.TransferUnspecified:
		g.Context.Log("Untagged transfer, assuming linear light.")
	case avutil.TransferLinear:
	default:
		g.Context.Log("Gray world color correction works on linear light only.")
	}
	return pixels.Edit(g.Context, frame, func(frame *avutil.Frame) {
		if frame.Color.Transfer == avutil.TransferUnspecified {
			frame.Color.Transfer = avutil.TransferLinear
		}
		g.correct(frame)
	})
}

// correct changes the colors of a picture.
//
// Parameters:
//   - frame: the picture.
func (g *grayWorld) correct(frame *avutil.Frame) {
	pixels := frame.Width * frame.Height
	if len(g.labs) != pixels {
		g.labs = make([][3]float32, pixels)
	}
	labs := g.labs
	var sumA, sumB float32
	eachRGBRow(frame, func(row rgbRow[float32]) {
		var rowA, rowB float32
		for x, r := range row.r {
			lms := fromRGBToLMS.convert([3]float32{r, row.g[x], row.b[x]})
			for i, v := range lms {
				if lms[i] = -1024; v > 0 {
					lms[i] = libm.Log32(v)
				}
			}
			lab := fromLMSToLAB.convert(lms)
			rowA, rowB = rowA+lab[1], rowB+lab[2]
			labs[x] = lab
		}
		sumA, sumB = sumA+rowA, sumB+rowB
		labs = labs[len(row.r):]
	})

	averageA, averageB := sumA/float32(pixels), sumB/float32(pixels)
	labs = g.labs
	eachRGBRow(frame, func(row rgbRow[float32]) {
		for x := range row.r {
			lab := labs[x]
			lms := fromLABToLMS.convert([3]float32{lab[0], lab[1] - averageA, lab[2] - averageB})
			for i, v := range lms {
				lms[i] = libm.Exp32(v)
			}
			rgb := fromLMSToRGB.convert(lms)
			row.r[x], row.g[x], row.b[x] = rgb[0], rgb[1], rgb[2]
		}
		labs = labs[len(row.r):]
	})
}
