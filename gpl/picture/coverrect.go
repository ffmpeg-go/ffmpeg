// filter that hides an object in the pictures
// Copyright (c) 2014-2015 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavfilter/vf_cover_rect.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"strconv"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
	"github.com/avsuite-go/ffmpeg/internal/stillimage"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "cover_rect", Description: "Find and cover a user specified object.", Options: []string{"cover", "mode"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			f := &objectCover{FormatFilter: pixels.NewFormatFilter(c, "yuv420p yuvj420p")}
			name := o.String("cover", "")
			if o.NamedInt("mode", 1, 0, 1, map[string]int{"cover": 0, "blur": 1}) == 1 {
				return f, nil
			}
			if name == "" {
				return nil, errors.New("the option cover is necessary")
			}
			cover, err := stillimage.Load(name)
			if err != nil {
				return nil, err
			}
			if cover.PixelFormat != avutil.PixelFormatYUV420P && cover.PixelFormat != avutil.PixelFormatYUVJ420P {
				cover.Release()
				return nil, errors.New("the picture must have the format yuv420p")
			}
			f.cover = cover
			return f, nil
		},
	})
}

// objectCover hides the object that the filter find_rect found.
type objectCover struct {
	pixels.FormatFilter
	cover *avutil.Frame // The picture for the position of the object. If it is nil, the filter uses the colors around the object.
}

// Close implements [avfilter.Closer].
func (c *objectCover) Close() {
	if c.cover != nil {
		c.cover.Release()
		c.cover = nil
	}
}

// FilterFrame implements [avfilter.FrameFilter].
func (c *objectCover) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	var area [4]int
	for i, name := range []string{"x", "y", "w", "h"} {
		text, _ := frame.Metadata.Get("lavfi.rect." + name)
		value, err := strconv.Atoi(text)
		if err != nil {
			return c.Context.Outputs[0].Push(frame) // The picture does not have the object.
		}
		area[i] = value
	}
	x, y, width, height := area[0], area[1], area[2], area[3]
	width, height = min(width+min(x, 0), frame.Width-max(x, 0)), min(height+min(y, 0), frame.Height-max(y, 0))
	if width <= 0 || height <= 0 || c.cover != nil && (width != c.cover.Width || height != c.cover.Height) {
		frame.Release()
		return errors.New("the size of the object is not correct")
	}
	x, y = min(max(x, 0), frame.Width-width), min(max(y, 0), frame.Height-height)
	return pixels.Edit(c.Context, frame, func(frame *avutil.Frame) {
		for p, plane := range pixels.PlaneRows(frame) {
			left, top, right, bottom := x, y, x+width, y+height
			if p > 0 {
				left, top = x/2, y/2
				right, bottom = left+(width+1)/2, top+(height+1)/2
			}
			if c.cover == nil {
				mixEdges(plane, left, top, right, bottom)
				continue
			}
			cover := pixels.PlaneRows(c.cover)[p]
			for row := top; row < bottom; row++ {
				copy(plane.Row(row)[left:right], cover.Row(row-top))
			}
		}
	})
}

// mixEdges replaces the pixels in a rectangle with a mix of the four pixels at the edges, in the same row and in the same column.
//
// Parameters:
//   - plane: the plane.
//   - left, top, right, bottom: the first pixel in the rectangle and the first pixel after it.
func mixEdges(plane pixels.RowSet, left, top, right, bottom int) {
	const one = 1 << 16
	for y := top; y < bottom; y++ {
		row := plane.Row(y)
		for x := left; x < right; x++ {
			sum, total := 0, 0
			// add uses the value of an edge. The factor is smaller for a larger distance.
			add := func(value uint8, distance int) {
				sum += int(value) * (one / distance)
				total += one / distance
			}
			if left > 0 {
				add(row[left-1], x-left+1)
			}
			if top > 0 {
				add(plane.Row(top - 1)[x], y-top+1)
			}
			if right < plane.Width {
				add(row[right], right-x)
			}
			if bottom < plane.Height {
				add(plane.Row(bottom)[x], bottom-y)
			}
			row[x] = uint8((sum + total/2) / max(total, 1))
		}
	}
}
