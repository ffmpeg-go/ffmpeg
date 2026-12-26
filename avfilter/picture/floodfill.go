// filter that changes the color of an area
// Copyright (c) 2017 Paul B Mahol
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

// Ported to Go from libavfilter/vf_floodfill.c in FFmpeg 9.1.

package picture

import (
	"math"
	"strconv"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "floodfill", Description: "Fill area with same color with another color.",
		Options: []string{"x", "y", "s0", "s1", "s2", "s3", "d0", "d1", "d2", "d3"},
		Inputs:  avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			f := &floodFill{FormatFilter: pixels.NewFormatFilter(c, fullPlaneFormats), x: o.Int("x", 0, 0, math.MaxUint16), y: o.Int("y", 0, 0, math.MaxUint16)}
			for i := range f.source {
				f.source[i] = o.Int("s"+strconv.Itoa(i), 0, -1, math.MaxUint16)
				f.color[i] = o.Int("d"+strconv.Itoa(i), 0, 0, math.MaxUint16)
			}
			return f, nil
		},
	})
}

// floodFill changes all pixels that have the same color as a pixel and connect to it.
type floodFill struct {
	pixels.FormatFilter
	x, y   int    // The position of the first pixel.
	source [4]int // The color to replace. A value of -1 selects the value of the first pixel.
	color  [4]int // The new color.
	points []pictureOffset
}

// FilterFrame implements [avfilter.FrameFilter].
func (f *floodFill) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	if f.x >= frame.Width || f.y >= frame.Height {
		return f.Context.Outputs[0].Push(frame)
	}
	return pixels.Edit(f.Context, frame, func(frame *avutil.Frame) {
		if frame.PixelFormat.Descriptor().Component[0].Depth > 8 {
			fillArea[uint16](f, frame)
		} else {
			fillArea[uint8](f, frame)
		}
	})
}

// fillArea changes a picture.
//
// Parameters:
//   - f: the filter.
//   - frame: the picture.
func fillArea[T uint8 | uint16](f *floodFill, frame *avutil.Frame) {
	var planes [4][]T
	var strides, source [4]int
	var color [4]T
	count := frame.PixelFormat.Descriptor().Planes()
	same := true
	for i := range count {
		planes[i] = avutil.View[T](frame.Data[i])
		strides[i] = len(avutil.View[T](frame.Data[i][:frame.Linesize[i]]))
		if source[i] = f.source[i]; source[i] < 0 {
			source[i] = int(planes[i][f.y*strides[i]+f.x])
		}
		color[i] = T(f.color[i])
		same = same && int(color[i]) == source[i]
	}
	if same {
		return
	}
	// change changes a pixel and keeps its position for later if the pixel has the color to replace.
	change := func(x, y int) {
		for i := range count {
			if int(planes[i][y*strides[i]+x]) != source[i] {
				return
			}
		}
		for i := range count {
			planes[i][y*strides[i]+x] = color[i]
		}
		f.points = append(f.points, pictureOffset{int32(x), int32(y)})
	}
	change(f.x, f.y)
	for len(f.points) > 0 {
		p := f.points[len(f.points)-1]
		f.points = f.points[:len(f.points)-1]
		x, y := int(p.x), int(p.y)
		if x > 0 {
			change(x-1, y)
		}
		if x < frame.Width-1 {
			change(x+1, y)
		}
		if y > 0 {
			change(x, y-1)
		}
		if y < frame.Height-1 {
			change(x, y+1)
		}
	}
}
