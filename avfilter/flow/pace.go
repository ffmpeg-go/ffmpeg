// filters that wait for a time
// Copyright (c) 2015 Nicolas George
// Copyright (c) 2018 Marton Balint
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

// Ported to Go from libavfilter/f_realtime.c and libavfilter/f_cue.c in FFmpeg 9.1.

package flow

import (
	"math"
	"time"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	for _, v := range []variant{
		{"realtime", "Slow down filtering to match realtime.", avfilter.VideoPads},
		{"arealtime", "Slow down filtering to match realtime.", avfilter.AudioPads},
	} {
		avfilter.Register(&avfilter.Descriptor{
			Name: v.name, Description: v.description, Options: []string{"limit", "speed"},
			Inputs: v.pads, Outputs: v.pads, KeepsSamples: true,
			New: func(_ *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
				speed := o.Float("speed", 1, 0x1p-1022, math.MaxFloat64)
				return &realTime{limit: float64(o.Duration("limit", 2e6)) / speed, speed: speed}, nil
			},
		})
	}
	for _, v := range []variant{
		{"cue", "Delay filtering to match a cue.", avfilter.VideoPads},
		{"acue", "Delay filtering to match a cue.", avfilter.AudioPads},
	} {
		avfilter.Register(&avfilter.Descriptor{
			Name: v.name, Description: v.description, Options: []string{"cue", "preroll", "buffer"},
			Inputs: v.pads, Outputs: v.pads, KeepsSamples: true,
			New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
				return &cue{
					context: c, start: time.UnixMicro(int64(o.Int("cue", 0, 0, math.MaxInt64))),
					preroll: o.Duration("preroll", 0), buffer: o.Duration("buffer", 0),
				}, nil
			},
		})
	}
}

// realTime sends each frame at its time.
type realTime struct {
	limit   float64 // The longest correct delay, in microseconds. A longer delay shows a jump in the times of the frames.
	speed   float64
	started bool
	start   time.Time // The moment that agrees with the time zero of the frames.
}

// AcceptsAllSizes tells the link that the size of the frames can change.
func (*realTime) AcceptsAllSizes() {}

// FilterFrame implements [avfilter.FrameFilter].
func (r *realTime) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	if frame.PTS != avutil.NoTimestamp {
		position := time.Duration(float64(avutil.RescaleTime(frame.PTS, in.TimeBase, avutil.Microseconds))/r.speed) * time.Microsecond
		delay := time.Until(r.start.Add(position))
		jump := r.started && math.Abs(float64(delay.Microseconds())) > r.limit
		if jump {
			in.Dst.Log("time discontinuity detected: %d us, resetting", delay.Microseconds())
		}
		if jump || !r.started {
			r.started, r.start = true, time.Now().Add(-position)
		} else {
			time.Sleep(delay)
		}
	}
	return in.Dst.Outputs[0].Push(frame)
}

// cue sends some frames immediately. Then it collects frames until a moment. After this moment, it sends all frames.
type cue struct {
	context         *avfilter.Context
	start           time.Time // The moment.
	preroll, buffer int64     // The durations of the first frames and of the collected frames, in microseconds.

	started, collects, runs bool
	firstPTS                int64 // The time of the first frame, or of the first collected frame, in microseconds.
}

// AcceptsAllSizes tells the link that the size of the frames can change.
func (*cue) AcceptsAllSizes() {}

// Activate implements [avfilter.Activator].
func (c *cue) Activate() error {
	if in := c.context.Inputs[0]; in.Queued() > 0 && !c.context.Outputs[0].Closed() && c.needsFrames(in) {
		return c.context.ForwardRequest()
	}
	return c.context.Step(func(frame *avutil.Frame) (*avutil.Frame, error) { return frame, nil }, nil)
}

// needsFrames tells if the filter must collect more frames. If it has sufficient frames, the function waits for the moment.
//
// Parameters:
//   - in: the input. Its queue has one frame or more.
func (c *cue) needsFrames(in *avfilter.Link) bool {
	if c.runs {
		return false
	}
	microseconds := func(frame *avutil.Frame) int64 {
		return avutil.RescaleTime(frame.PTS, in.TimeBase, avutil.Microseconds)
	}
	pts := microseconds(in.Peek(0))
	if !c.started {
		c.started, c.firstPTS = true, pts
	}
	if !c.collects {
		if pts-c.firstPTS < c.preroll {
			return false
		}
		c.collects, c.firstPTS = true, pts
	}
	remaining := time.Until(c.start)
	if remaining > 0 && !in.Closed() && microseconds(in.Peek(in.Queued()-1))-c.firstPTS < c.buffer {
		return true
	}
	time.Sleep(remaining)
	c.runs = true
	return false
}
