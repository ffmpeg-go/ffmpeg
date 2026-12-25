// filters that do not change the frames
// Copyright (c) 2007 Bobby Bingham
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

// Ported to Go from libavfilter/vf_null.c, libavfilter/af_anull.c, libavfilter/vf_copy.c, libavfilter/af_acopy.c, libavfilter/vsink_nullsink.c, libavfilter/asink_anullsink.c and libavfilter/split.c in FFmpeg 9.1.

// Package flow has filters that select, count, copy and time the frames, and filters that select the format.
package flow

import (
	"github.com/ffmpeg-go/ffmpeg/avfilter"
	"github.com/ffmpeg-go/ffmpeg/avutil"
)

// variant describes the video filter or the audio filter of a pair with the same code.
type variant struct {
	name, description string
	pads              []avfilter.Pad
}

func init() {
	for _, v := range []variant{
		{"null", "Pass the source unchanged to the output.", avfilter.VideoPads},
		{"anull", "Pass the source unchanged to the output.", avfilter.AudioPads},
	} {
		avfilter.Register(&avfilter.Descriptor{
			Name: v.name, Description: v.description, Inputs: v.pads, Outputs: v.pads, KeepsSamples: true,
			New: func(*avfilter.Context, *avutil.Options) (avfilter.Filter, error) { return pass{}, nil },
		})
	}
	for _, v := range []variant{
		{"copy", "Copy the input video unchanged to the output.", avfilter.VideoPads},
		{"acopy", "Copy the input audio unchanged to the output.", avfilter.AudioPads},
	} {
		avfilter.Register(&avfilter.Descriptor{
			Name: v.name, Description: v.description, Inputs: v.pads, Outputs: v.pads, KeepsSamples: true,
			New: func(*avfilter.Context, *avutil.Options) (avfilter.Filter, error) { return duplicate{}, nil },
		})
	}
	for _, v := range []variant{
		{"nullsink", "Do absolutely nothing with the input video.", avfilter.VideoPads},
		{"anullsink", "Do absolutely nothing with the input audio.", avfilter.AudioPads},
	} {
		avfilter.Register(&avfilter.Descriptor{
			Name: v.name, Description: v.description, Inputs: v.pads,
			New: func(*avfilter.Context, *avutil.Options) (avfilter.Filter, error) { return discard{}, nil },
		})
	}
	for _, v := range []variant{
		{"split", "Pass on the input to N video outputs.", avfilter.VideoPads},
		{"asplit", "Pass on the audio input to N audio outputs.", avfilter.AudioPads},
	} {
		avfilter.Register(&avfilter.Descriptor{
			Name: v.name, Description: v.description, Options: []string{"outputs"}, Inputs: v.pads, KeepsSamples: true,
			New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
				c.SetOutputs(avfilter.NumberedPads("output", v.pads[0].Type, o.Int("outputs", 2, 1, 1<<15)))
				return &split{c}, nil
			},
		})
	}
}

// pass sends each frame to the output. The default functions of the graph do this.
type pass struct{}

// duplicate copies each frame.
type duplicate struct{}

// FilterFrame implements [avfilter.FrameFilter].
func (duplicate) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	copied, err := frame.Copy()
	frame.Release()
	if err != nil {
		return err
	}
	return in.Dst.Outputs[0].Push(copied)
}

// discard ignores all frames.
type discard struct{}

// FilterFrame implements [avfilter.FrameFilter].
func (discard) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	frame.Release()
	return nil
}

// split sends each frame to all outputs.
type split struct{ context *avfilter.Context }

// Activate implements [avfilter.Activator].
func (s *split) Activate() error {
	c := s.context
	in := c.Inputs[0]
	var open []*avfilter.Link
	for _, out := range c.Outputs {
		if !out.Closed() {
			open = append(open, out)
		}
	}
	if open == nil {
		in.Close()
		return nil
	}
	if frame := in.Next(); frame != nil {
		defer frame.Release()
		for _, out := range open {
			if err := out.Push(frame.Share()); err != nil {
				return err
			}
		}
		return nil
	}
	if status, pts := in.Status(); status != nil {
		for _, out := range open {
			out.Finish(status, pts)
		}
		return nil
	}
	return c.ForwardRequest()
}

// ConfigureOutput implements [avfilter.OutputConfigurer]. The graph copies all properties from the input.
func (s *split) ConfigureOutput(*avfilter.Link) error { return nil }
