// filters that put the frames of several inputs in the order of their times
// Copyright (c) 2013 Stefano Sabatini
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

// Ported to Go from libavfilter/f_interleave.c in FFmpeg 9.1.

package flow

import (
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	for _, v := range []variant{
		{"interleave", "Temporally interleave video inputs.", avfilter.VideoPads},
		{"ainterleave", "Temporally interleave audio inputs.", avfilter.AudioPads},
	} {
		avfilter.Register(&avfilter.Descriptor{
			Name: v.name, Description: v.description,
			Options: []string{"nb_inputs", "duration"}, Aliases: map[string]string{"n": "nb_inputs"},
			Outputs: v.pads, KeepsSamples: true,
			New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
				c.SetInputs(avfilter.NumberedPads("input", v.pads[0].Type, o.Int("nb_inputs", 2, 1, 1<<15)))
				return &interleave{context: c, duration: avutil.Choice(o, "duration", longestInput, map[string]inputDuration{
					"longest": longestInput, "shortest": shortestInput, "first": firstInput,
				})}, nil
			},
		})
	}
}

// inputDuration selects the input that gives the end of the output.
type inputDuration int

const (
	longestInput inputDuration = iota
	shortestInput
	firstInput
)

// interleave sends the frames of all inputs in the order of their times.
type interleave struct {
	context  *avfilter.Context
	duration inputDuration
	pts      int64 // The time of the last frame, in microseconds.
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (i *interleave) ConfigureOutput(out *avfilter.Link) error {
	if out.Type == avutil.MediaAudio {
		return nil // As in FFmpeg, the time base of the first input stays, although the times are in microseconds.
	}
	first := i.context.Inputs[0]
	for index, in := range i.context.Inputs {
		if in.Width != first.Width || in.Height != first.Height || in.SampleAspect != first.SampleAspect {
			return fmt.Errorf("the size %dx%d and the aspect ratio %s of input %d do not agree with %dx%d and %s of the first input",
				in.Width, in.Height, in.SampleAspect, index, first.Width, first.Height, first.SampleAspect)
		}
	}
	out.TimeBase, out.FrameRate = avutil.Microseconds, avutil.Rational{Num: 1} // The frame rate is not constant.
	return nil
}

// AcceptsAllSizes tells the link that the size of the frames can change.
func (i *interleave) AcceptsAllSizes() {}

// Activate implements [avfilter.Activator].
func (i *interleave) Activate() error {
	c := i.context
	if c.StopIfClosed() {
		return nil
	}
	out := c.Outputs[0]
	ended, firstEnded := 0, false
	var empty *avfilter.Link // The first input that must supply a frame.
	for index, in := range c.Inputs {
		if status, _ := in.Status(); status != nil {
			ended++
			firstEnded = firstEnded || index == 0
		} else if in.Queued() == 0 && empty == nil {
			empty = in
		}
	}
	if ended == len(c.Inputs) || ended > 0 && i.duration == shortestInput || firstEnded && i.duration == firstInput {
		out.Finish(io.EOF, i.pts)
		return nil
	}
	if empty == nil {
		return i.sendFirst(out)
	}
	if !out.Wanted() {
		return avfilter.ErrNotReady
	}
	empty.Request()
	return nil
}

// sendFirst sends the frame with the smallest time.
//
// Parameters:
//   - out: the output.
func (i *interleave) sendFirst(out *avfilter.Link) error {
	var first *avfilter.Link
	pts := int64(math.MaxInt64)
	for _, in := range i.context.Inputs {
		frame := in.Peek(0)
		if frame == nil {
			continue
		}
		if frame.PTS == avutil.NoTimestamp {
			return errors.New("a frame has no time")
		}
		if v := avutil.RescaleTime(frame.PTS, in.TimeBase, avutil.Microseconds); v < pts {
			first, pts = in, v
		}
	}
	frame := first.Next()
	frame.PTS, i.pts = pts, pts
	return out.Push(frame)
}
