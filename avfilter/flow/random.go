// filter that changes the order of frames
// Copyright (c) 2015 Paul B Mahol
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

// Ported to Go from libavfilter/vf_random.c in FFmpeg 9.1.

package flow

import (
	"math"
	"math/rand/v2"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/lfg"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "random", Description: "Return random frames.", Options: []string{"frames", "seed"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			r := &random{
				reverse: reverse{context: c, prepare: func(*avutil.Frame) error { return nil }}, size: o.Int("frames", 30, 2, 512),
			}
			r.generator = lfg.New(readSeed(o))
			return r, nil
		},
	})
}

// readSeed reads the option with the start value of the random numbers. By default, the value is random.
//
// Parameters:
//   - o: the options.
func readSeed(o *avutil.Options) uint32 {
	if seed := o.Int("seed", -1, -1, math.MaxUint32); seed >= 0 {
		return uint32(seed)
	}
	return rand.Uint32()
}

// random keeps some frames. For each new frame, it sends one of them. At the end, it sends the other frames in the opposite order.
// The times stay in the usual order.
type random struct {
	reverse
	size      int // The number of frames to keep.
	generator lfg.Generator
}

// FilterFrame implements [avfilter.FrameFilter].
func (r *random) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	if len(r.frames) < r.size {
		return r.reverse.FilterFrame(in, frame)
	}
	index := int(r.generator.Next() % uint32(r.size))
	out := r.frames[index]
	r.frames[index] = frame
	r.times = append(r.times, interval{frame.PTS, frame.Duration})
	out.PTS, out.Duration = r.times[0].pts, r.times[0].duration
	r.times = r.times[1:]
	return r.context.Outputs[0].Push(out)
}
