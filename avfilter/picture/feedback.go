// a filter that lets other filters change a part of the picture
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

// Ported to Go from libavfilter/vf_feedback.c in FFmpeg 9.1.

package picture

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "feedback", Description: "Apply feedback video filter.", Options: []string{"x", "y", "w", "h"}, Timeline: avfilter.InternalTimeline,
		Inputs:  []avfilter.Pad{{Name: "default", Type: avutil.MediaVideo}, {Name: "feedin", Type: avutil.MediaVideo}},
		Outputs: []avfilter.Pad{{Name: "default", Type: avutil.MediaVideo}, {Name: "feedout", Type: avutil.MediaVideo}},
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &feedback{
				AnyFormat: pixels.NewAnyFormat(c, avutil.PixelBitstream|avutil.PixelHardware|avutil.PixelPalette),
				x:         o.Int("x", 0, 0, math.MaxInt32), y: o.Int("y", 0, 0, math.MaxInt32),
				width: o.Int("w", 0, 0, math.MaxInt32), height: o.Int("h", 0, 0, math.MaxInt32),
			}, nil
		},
	})
}

// feedback sends a rectangle of each picture to other filters, and puts their result in the picture.
type feedback struct {
	pixels.AnyFormat
	x, y, width, height int
	waiting             []*avutil.Frame // The pictures that wait for the result of the other filters.
}

// limit moves the rectangle into the picture.
func (f *feedback) limit() {
	in := f.Context.Inputs[0]
	if f.x >= in.Width {
		f.x = 0
	}
	if f.y >= in.Height {
		f.y = 0
	}
	if f.width <= 0 {
		f.width = in.Width - f.x
	}
	if f.height <= 0 {
		f.height = in.Height - f.y
	}
	f.width, f.height = min(f.width, in.Width), min(f.height, in.Height)
	f.x, f.y = min(f.x, in.Width-f.width), min(f.y, in.Height-f.height)
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (f *feedback) ConfigureOutput(out *avfilter.Link) error {
	f.limit()
	if out == f.Context.Outputs[1] {
		out.Width, out.Height = f.width, f.height
	}
	return nil
}

// cut returns the planes of a picture. They start at the rectangle.
//
// Parameters:
//   - frame: the picture.
func (f *feedback) cut(frame *avutil.Frame) [][]byte {
	d := frame.PixelFormat.Descriptor()
	steps := d.PixelSteps()
	planes := make([][]byte, len(frame.Data))
	for p, data := range frame.Data {
		x, y := f.x, f.y
		if p == 1 || p == 2 {
			x, y = x>>d.ChromaShiftX, y>>d.ChromaShiftY
		}
		planes[p] = data[y*frame.Linesize[p]+x*steps[p]:]
	}
	return planes
}

// complete puts the result of the other filters in the oldest picture and sends the picture.
//
// Parameters:
//   - result: the result.
func (f *feedback) complete(result *avutil.Frame) error {
	defer result.Release()
	frame := f.waiting[0]
	f.waiting = f.waiting[1:]
	if err := frame.MakeWritable(); err != nil {
		return err
	}
	d := frame.PixelFormat.Descriptor()
	steps := d.PixelSteps()
	for p, dst := range f.cut(frame) {
		width, height := min(result.Width, f.width), min(result.Height, f.height)
		shift, last := 0, height-1
		if p == 1 || p == 2 {
			width, shift = width>>d.ChromaShiftX, d.ChromaShiftY
		}
		// If the rectangle starts in the middle of a chroma row, it can have one more row than the result.
		for y := range (f.y+last)>>shift - f.y>>shift + 1 {
			copy(dst[y*frame.Linesize[p]:][:width*steps[p]], result.Data[p][min(y, last>>shift)*result.Linesize[p]:])
		}
	}
	return f.Context.Outputs[0].Push(frame)
}

// Activate implements [avfilter.Activator].
func (f *feedback) Activate() error {
	c := f.Context
	if c.StopIfClosed() {
		return nil
	}
	if len(f.waiting) > 0 {
		if result := c.Inputs[1].Next(); result != nil {
			return f.complete(result)
		}
	}
	if frame := c.Inputs[0].Next(); frame != nil {
		if c.Disabled {
			return c.Outputs[0].Push(frame)
		}
		part := frame.Share()
		part.Data = f.cut(frame)
		part.Width, part.Height = f.width, f.height
		f.waiting = append(f.waiting, frame)
		return c.Outputs[1].Push(part)
	}
	for _, in := range c.Inputs {
		if status, pts := in.Status(); status != nil {
			for _, out := range c.Outputs {
				out.Finish(status, pts)
			}
			return nil
		}
	}
	switch {
	case !c.Disabled && c.Outputs[1].Wanted():
		c.Inputs[0].Request()
	case c.Outputs[0].Wanted():
		c.Inputs[0].Request()
		if !c.Disabled {
			c.Inputs[1].Request()
		}
	default:
		return avfilter.ErrNotReady
	}
	return nil
}

// Close implements [avfilter.Closer].
func (f *feedback) Close() {
	for _, frame := range f.waiting {
		frame.Release()
	}
}
