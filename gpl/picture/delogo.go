// a filter that hides a logo
// Copyright (c) 2002 Jindrich Makovicka <makovick@gmail.com>
// Copyright (c) 2011 Stefano Sabatini
// Copyright (c) 2013, 2015 Jean Delvare <jdelvare@suse.com>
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

// Ported to Go from libavfilter/vf_delogo.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "delogo", Description: "Remove logo from input video.", Timeline: avfilter.GenericTimeline,
		Options: []string{"x", "y", "w", "h", "show"}, Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads, New: newLogoRemover,
	})
}

// logoArea is the rectangle with the logo, in pixels.
type logoArea struct{ x, y, width, height int }

// logoRemover replaces a rectangle with colors that it calculates from the pixels around the rectangle.
type logoRemover struct {
	pixels.FormatFilter
	expressions [4]*eval.Expression // For the position and the size of the logo.
	show        bool                // Draw a line around the rectangle.
}

// newLogoRemover makes the filter delogo.
func newLogoRemover(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	l := &logoRemover{
		FormatFilter: pixels.NewFormatFilter(c, "yuv444p yuv422p yuv420p yuv411p yuv410p yuv440p yuva420p gray"), show: o.Bool("show", false),
	}
	for i, name := range []string{"x", "y", "w", "h"} {
		var err error
		if l.expressions[i], err = eval.Parse(o.String(name, "-1"), []string{"x", "y", "w", "h", "n", "t"}); err != nil {
			return nil, fmt.Errorf("the option %s is not correct: %w", name, err)
		}
	}
	if a := l.area(0, 0); a.x == -1 || a.y == -1 || a.width == -1 || a.height == -1 {
		return nil, errors.New("the options x, y, w and h are necessary")
	}
	return l, nil
}

// area calculates the position and the size of the logo.
//
// Parameters:
//   - number: the number of the frame.
//   - time: the time of the frame in seconds.
func (l *logoRemover) area(number, time float64) logoArea {
	var v [4]int
	for i, e := range l.expressions {
		v[i] = int(pixels.ToInt32(e.Eval([]float64{0, 0, 0, 0, number, time})))
	}
	return logoArea{v[0], v[1], v[2], v[3]}
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (l *logoRemover) ConfigureInput(in *avfilter.Link) error {
	// There must be at least one pixel on each side of the logo.
	if a := l.area(0, 0); a.x < 1 || a.y < 1 || a.x+a.width >= in.Width || a.y+a.height >= in.Height {
		return errors.New("the logo is outside the picture")
	}
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (l *logoRemover) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	a := l.area(float64(in.FramesOut), in.PTSSeconds(frame.PTS))
	if a.x <= 0 || a.y <= 0 || a.x+a.width > in.Width || a.y+a.height > in.Height {
		l.Context.Log("Logo area is outside of the frame, auto set the area inside of the frame")
	}
	fit := func(position, size *int, limit int) {
		if *position <= 0 {
			*position = 2
		}
		*size = min(*size, limit-*position)
	}
	fit(&a.x, &a.width, in.Width)
	fit(&a.y, &a.height, in.Height)
	return pixels.Edit(l.Context, frame, func(frame *avutil.Frame) {
		d := frame.PixelFormat.Descriptor()
		for plane := range d.Planes() {
			shiftX, shiftY := 0, 0
			if plane == 1 || plane == 2 {
				shiftX, shiftY = d.ChromaShiftX, d.ChromaShiftY
			}
			// The area for the function includes one pixel on each side.
			left, top := (a.x-1)>>shiftX, (a.y-1)>>shiftY
			right := (a.x+a.width+1<<shiftX)>>shiftX - 1
			bottom := (a.y+a.height+1<<shiftY)>>shiftY - 1
			l.fill(frame, plane, left, top, right, bottom)
		}
	})
}

// fill calculates the pixels inside a rectangle. The sides of the rectangle do not change. Each new pixel is the mean value of
// the pixels on the four sides, and the near ones have a larger effect.
//
// Parameters:
//   - frame: the picture.
//   - plane: the index of the plane.
//   - left, top, right, bottom: the sides of the rectangle.
func (l *logoRemover) fill(frame *avutil.Frame, plane, left, top, right, bottom int) {
	width, height := pixels.PlaneSize(frame, plane)
	right, bottom = min(right, width-1), min(bottom, height-1)
	if right-left < 2 || bottom-top < 2 {
		return
	}
	aspectX, aspectY := uint64(1), uint64(1)
	if aspect := frame.SampleAspect; aspect.Num != 0 {
		aspectX, aspectY = uint64(aspect.Num), uint64(aspect.Den)
	}
	row := func(y int) []uint8 { return pixels.PlaneRow[uint8](frame, plane, y, width) }
	three := func(a, b, c uint8) uint64 { return uint64(a) + uint64(b) + uint64(c) }
	above, below := row(top)[left:right+1], row(bottom)[left:right+1]
	for y := top + 1; y < bottom; y++ {
		previous, dst, next := row(y - 1)[left:right+1], row(y)[left:right+1], row(y + 1)[left:right+1]
		last := len(dst) - 1
		leftSum, rightSum := three(dst[0], previous[0], next[0]), three(dst[last], previous[last], next[last])
		toTop, toBottom := uint64(y-top), uint64(bottom-y)
		for x := 1; x < last; x++ {
			if l.show && (y == top+1 || y == bottom-1 || x == 1 || x == last-1) {
				dst[x] = 0
				continue
			}
			toLeft, toRight := uint64(x), uint64(last-x)
			horizontal, vertical := toTop*toBottom*aspectY, toLeft*toRight*aspectX
			sum := (leftSum*toRight+rightSum*toLeft)*horizontal +
				(three(above[x-1], above[x], above[x+1])*toBottom+three(below[x-1], below[x], below[x+1])*toTop)*vertical
			weight := 3 * ((toLeft+toRight)*horizontal + (toTop+toBottom)*vertical)
			dst[x] = uint8((sum + weight/2) / weight)
		}
	}
}
