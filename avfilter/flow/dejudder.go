// The filter dejudder.
// Copyright (c) 2014 Nicholas Robbins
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

// Ported to Go from libavfilter/vf_dejudder.c in FFmpeg 9.1.

package flow

import (
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "dejudder", Description: "Remove judder produced by pullup.", Options: []string{"cycle"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			cycle := o.Int("cycle", 4, 2, 240)
			return &dejudder{context: c, cycle: int64(cycle), times: make([]int64, cycle+2)}, nil
		},
	})
}

// dejudder makes the durations of the frames equal. It uses the mean duration of the frames in a cycle.
type dejudder struct {
	context *avfilter.Context
	cycle   int64   // The number of frames after which the pattern of the durations starts again.
	times   []int64 // The times of the last frames. New frames replace old frames in a circle.
	oldest  int     // The index in times of the frame before the cycle. The next frame replaces the frame after this one.
	frames  int     // The number of the first frames, up to the length of times.
	pts     int64   // The time of the last frame of the output.
}

// AcceptsAllSizes tells the link that the size of the frames can change.
func (*dejudder) AcceptsAllSizes() {}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (d *dejudder) ConfigureOutput(out *avfilter.Link) error {
	in := d.context.Inputs[0]
	out.TimeBase = in.TimeBase.Mul(avutil.Rational{Num: 1, Den: int(2 * d.cycle)})
	out.FrameRate = in.FrameRate.Mul(avutil.Rational{Num: int(2 * d.cycle), Den: 1})
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (d *dejudder) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	next := frame.PTS
	if next == avutil.NoTimestamp {
		return d.context.Outputs[0].Push(frame)
	}
	at := func(distance int) *int64 { return &d.times[(d.oldest+distance)%len(d.times)] }
	first, replaced, second, last := at(0), at(1), at(2), at(3)
	if d.frames < len(d.times) {
		d.frames++
		d.pts = next * 2 * d.cycle
	} else {
		if next < *replaced {
			// The time jumps back. The filter moves the old times to agree with the new time.
			offset := next + *second - *last - *first
			for i := range d.times {
				d.times[i] += offset
			}
		}
		d.pts += (d.cycle-1)*(*second-*first) + (d.cycle+1)*(next-*last)
	}
	*replaced = next
	d.oldest = (d.oldest + 1) % len(d.times)
	frame.PTS = d.pts
	return d.context.Outputs[0].Push(frame)
}
