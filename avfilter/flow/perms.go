// copies of frames for the test of other filters
// Copyright (c) 2013 Clément Bœsch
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

// Ported to Go from libavfilter/f_perms.c in FFmpeg 9.1.

package flow

import (
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/lfg"
)

func init() {
	for _, v := range []variant{
		{"perms", "Set permissions for the output video frame.", avfilter.VideoPads},
		{"aperms", "Set permissions for the output audio frame.", avfilter.AudioPads},
	} {
		avfilter.Register(&avfilter.Descriptor{
			Name: v.name, Description: v.description, Options: []string{"mode", "seed"}, Timeline: avfilter.GenericTimeline,
			Commands: avfilter.Except("seed"),
			Inputs:   v.pads, Outputs: v.pads, KeepsSamples: true, New: newPermissions,
		})
	}
}

// permissions makes sure that the next filter can change some of the frames in place.
//
// FFmpeg also has frames that must not change. But the next filter gets them after this filter released its own frame, and
// then nothing prevents a change. Thus those frames are usual frames here.
type permissions struct {
	// makeWritable tells if a frame must have its own memory.
	makeWritable func(frame *avutil.Frame) bool
}

// newPermissions reads the options.
//
// Parameters:
//   - c: the filter.
//   - o: the options.
func newPermissions(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	seed := readSeed(o)
	c.Log("random seed: 0x%08x", seed)
	never := func(*avutil.Frame) bool { return false }
	always := func(*avutil.Frame) bool { return true }
	generator := lfg.New(seed)
	random := func(*avutil.Frame) bool { return generator.Next()&1 != 0 }
	choices := []func(*avutil.Frame) bool{never, never, always, always, random}
	mode := o.NamedInt("mode", 0, 0, len(choices)-1, map[string]int{"none": 0, "ro": 1, "rw": 2, "toggle": 3, "random": 4})
	return permissions{choices[mode]}, nil
}

// AcceptsAllSizes tells the link that the size of the frames can change.
func (permissions) AcceptsAllSizes() {}

// FilterFrame implements [avfilter.FrameFilter].
func (p permissions) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	if p.makeWritable(frame) && !frame.Writable() {
		return duplicate{}.FilterFrame(in, frame)
	}
	return in.Dst.Outputs[0].Push(frame)
}
