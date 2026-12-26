// filter that replaces frames with a still picture
// Copyright (c) 2019 Paul B Mahol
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

// Ported to Go from libavfilter/vf_freezeframes.c in FFmpeg 9.1.

package flow

import (
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "freezeframes", Description: "Freeze video frames.", Options: []string{"first", "last", "replace"},
		Inputs:  []avfilter.Pad{{Name: "source", Type: avutil.MediaVideo}, {Name: "replace", Type: avutil.MediaVideo}},
		Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			number := func(name string) int64 { return int64(o.Int(name, 0, 0, math.MaxInt64)) }
			return &freeze{context: c, first: number("first"), last: number("last"), index: number("replace")}, nil
		},
	})
}

// freeze replaces the pictures of some frames with one picture from the second input. The times do not change.
type freeze struct {
	context     *avfilter.Context
	first, last int64         // The indexes of the frames to replace.
	index       int64         // The index of the picture in the second input.
	picture     *avutil.Frame // The picture, or nil before it comes.
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (f *freeze) ConfigureOutput(*avfilter.Link) error {
	if a, b := f.context.Inputs[0], f.context.Inputs[1]; a.Width != b.Width || a.Height != b.Height {
		return fmt.Errorf("the pictures have different sizes: %dx%d and %dx%d", a.Width, a.Height, b.Width, b.Height)
	}
	return nil
}

// Close implements [avfilter.Closer].
func (f *freeze) Close() {
	if f.picture != nil {
		f.picture.Release()
		f.picture = nil
	}
}

// Activate implements [avfilter.Activator].
func (f *freeze) Activate() error {
	if f.context.StopIfClosed() {
		return nil
	}
	main, second, out := f.context.Inputs[0], f.context.Inputs[1], f.context.Outputs[0]
	replaces := main.FramesOut >= f.first && main.FramesOut <= f.last
	if !replaces || f.picture != nil {
		if frame := main.Next(); frame != nil {
			if replaces {
				pts := frame.PTS
				frame.Release()
				frame = f.picture.Share()
				frame.PTS = pts
			}
			return out.Push(frame)
		}
	}
	isPicture := second.FramesOut == f.index
	if frame := second.Next(); frame != nil {
		if isPicture {
			f.picture = frame
		} else {
			frame.Release()
		}
	}
	for _, in := range f.context.Inputs {
		if status, pts := in.Status(); status != nil {
			out.Finish(status, pts)
			return nil
		}
	}
	if !out.Wanted() {
		return avfilter.ErrNotReady
	}
	if !replaces || f.picture != nil {
		main.Request()
	}
	if f.picture == nil {
		second.Request()
	}
	return nil
}
