// Filters that put pictures next to each other
// Copyright (c) 2015 Paul B. Mahol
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

// Ported to Go from libavfilter/vf_stack.c in FFmpeg 9.1.

package picture

import (
	"fmt"
	"math"

	"github.com/ffmpeg-go/ffmpeg/avfilter"
	"github.com/ffmpeg-go/ffmpeg/avutil"
)

func init() {
	for _, d := range []struct {
		name, direction string
		vertical        bool
	}{{"hstack", "horizontally", false}, {"vstack", "vertically", true}} {
		avfilter.Register(&avfilter.Descriptor{
			Name: d.name, Description: "Stack video inputs " + d.direction + ".",
			Options: []string{"inputs", "shortest"}, Outputs: avfilter.VideoPads,
			New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
				c.SetInputs(avfilter.NumberedPads("input", avutil.MediaVideo, o.Int("inputs", 2, 2, 1<<15)))
				return &stack{context: c, vertical: d.vertical, shortest: o.Bool("shortest", false)}, nil
			},
		})
	}
}

// stack makes one picture from the pictures of all inputs.
type stack struct {
	avfilter.Synchronizer
	context  *avfilter.Context
	vertical bool
	shortest bool // Stop when one of the inputs is at its end.
}

// Negotiate implements [avfilter.Negotiator].
func (s *stack) Negotiate() error {
	s.context.SetCommon(avfilter.Formats{PixelFormats: avfilter.AnyPixelFormat(func(d *avutil.PixelDescriptor) bool {
		return d.Flags&(avutil.PixelBitstream|avutil.PixelHardware|avutil.PixelPalette) == 0
	})})
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (s *stack) ConfigureOutput(out *avfilter.Link) error {
	first := s.context.Inputs[0]
	out.FrameRate, out.SampleAspect = first.FrameRate, first.SampleAspect
	width, height := 0, 0
	inputs := make([]avfilter.SyncInput, len(s.context.Inputs))
	for i, in := range s.context.Inputs {
		if s.vertical {
			width = in.Width
			height += in.Height
		} else {
			width += in.Width
			height = in.Height
		}
		if s.vertical && in.Width != first.Width || !s.vertical && in.Height != first.Height {
			return fmt.Errorf("the size %dx%d of input %d does not agree with the size %dx%d of the first input",
				in.Width, in.Height, i, first.Width, first.Height)
		}
		if max(width, height) > math.MaxInt32 {
			return fmt.Errorf("the size of the output is too large")
		}
		if in.FrameRate != first.FrameRate {
			out.FrameRate = avutil.Rational{Num: 1} // The frame rate of the output is not constant.
		}
		inputs[i] = avfilter.SyncInput{Level: 1, Before: avfilter.ExtensionStop, After: avfilter.ExtensionInfinity}
		if s.shortest {
			inputs[i].After = avfilter.ExtensionStop
		}
	}
	out.Width, out.Height = width, height
	err := s.Start(s.context, avfilter.SyncOptions{RepeatLast: true}, s.makeFrame, inputs...)
	out.TimeBase = s.TimeBase
	return err
}

// makeFrame sends one picture to the output.
func (s *stack) makeFrame() error {
	link := s.context.Outputs[0]
	out, err := link.NewVideoFrame()
	if err != nil {
		return err
	}
	out.PTS = avutil.RescaleTime(s.PTS, s.TimeBase, link.TimeBase)
	d := link.PixelFormat.Descriptor()
	x, y := 0, 0
	for i := range s.context.Inputs {
		in := s.Current(i)
		widths, err := avutil.ImageLinesizes(in.PixelFormat, in.Width)
		if err != nil {
			return err
		}
		left, err := avutil.ImageLinesizes(in.PixelFormat, x)
		if err != nil {
			return err
		}
		for p := range out.Data {
			start := d.PlaneHeight(p, y)*out.Linesize[p] + left[p]
			avutil.CopyRows(out.Data[p][start:], in.Data[p], out.Linesize[p], in.Linesize[p], widths[p], d.PlaneHeight(p, in.Height))
		}
		if s.vertical {
			y += in.Height
		} else {
			x += in.Width
		}
	}
	return link.Push(out)
}
