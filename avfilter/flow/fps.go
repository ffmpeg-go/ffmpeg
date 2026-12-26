// force constant frame rate filter
// Copyright 2007 Bobby Bingham
// Copyright 2012 Robert Nagy <ronag89 gmail com>
// Copyright 2012 Anton Khirnov <anton khirnov net>
// Copyright 2018 Calvin Walton <calvin.walton@kepstin.ca>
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

// Ported to Go from libavfilter/vf_fps.c in FFmpeg 9.1.

package flow

import (
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
	"github.com/avsuite-go/ffmpeg/internal/captions"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "fps", Description: "Force constant framerate.",
		Options: []string{"fps", "start_time", "round", "eof_action"},
		Inputs:  avfilter.VideoPads, Outputs: avfilter.VideoPads, KeepsSamples: true, New: newFPS,
	})
}

// fps repeats and removes frames to make the time between them constant.
type fps struct {
	allSizes
	context      *avfilter.Context
	rate         string // The expression for the new rate.
	startTime    float64
	rounding     avutil.Rounding
	passLast     bool // Keep the last frame until its end, although the time is not a multiple of the new duration.
	inputOffset  int64
	outputOffset int64

	frames      []*avutil.Frame // At most two frames. Their times are in the time base of the output.
	repeated    int             // The number of times that the filter sent the first frame.
	sent        int
	next        int64 // The time of the next output frame.
	lastInput   int64
	lastTrimmed bool // The last frame ended before the start time.
	status      error
	end         int64
	captions    *captions.Queue
}

// noStart shows that the user gave no start time.
const noStart = math.MaxFloat64

// newFPS makes the filter fps.
func newFPS(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	return &fps{
		context: c, rate: o.String("fps", "25"), startTime: o.Float("start_time", noStart, -noStart, noStart),
		rounding: avutil.Choice(o, "round", avutil.RoundNearest, map[string]avutil.Rounding{
			"zero": avutil.RoundZero, "inf": avutil.RoundInfinity, "down": avutil.RoundDown, "up": avutil.RoundUp, "near": avutil.RoundNearest,
		}),
		passLast: avutil.Choice(o, "eof_action", 0, map[string]int{"round": 0, "pass": 1}) == 1,
		next:     avutil.NoTimestamp, end: avutil.NoTimestamp,
	}, nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (f *fps) ConfigureOutput(out *avfilter.Link) error {
	in := f.context.Inputs[0]
	v, err := eval.Calculate(f.rate, strings.Fields("source_fps ntsc pal film ntsc_film"),
		[]float64{in.FrameRate.Float(), 30000. / 1001, 25, 24, 24000. / 1001})
	if err != nil {
		return err
	}
	out.FrameRate = avutil.FromFloat(v, math.MaxInt32)
	out.TimeBase = out.FrameRate.Inverse()
	f.captions = captions.NewQueue(out.FrameRate)
	if f.startTime != noStart {
		start := int64(f.startTime * 1000000)
		f.inputOffset = rescale(start, avutil.Microseconds, in.TimeBase, f.rounding)
		f.outputOffset = rescale(start, avutil.Microseconds, out.TimeBase, f.rounding)
		f.next = f.outputOffset
	}
	return nil
}

// rescale converts a time to a different time base.
//
// Parameters:
//   - pts: the time.
//   - from, to: the time bases.
//   - rounding: the method for a result that is not an integer.
func rescale(pts int64, from, to avutil.Rational, rounding avutil.Rounding) int64 {
	if pts == avutil.NoTimestamp || pts == math.MaxInt64 {
		return pts
	}
	return avutil.Rescale(pts, int64(from.Num)*int64(to.Den), int64(from.Den)*int64(to.Num), rounding)
}

// Close implements [avfilter.Closer].
func (f *fps) Close() {
	for len(f.frames) > 0 {
		f.drop()
	}
}

// drop removes the first frame.
func (f *fps) drop() {
	f.frames[0].Release()
	f.frames = f.frames[1:]
	f.sent += f.repeated
	f.repeated = 0
}

// Activate implements [avfilter.Activator].
func (f *fps) Activate() error {
	c := f.context
	if c.StopIfClosed() {
		return nil
	}
	in, out := c.Inputs[0], c.Outputs[0]
	if f.status == nil {
		for len(f.frames) < 2 && in.Queued() > 0 {
			frame := in.Next()
			f.lastInput = frame.PTS
			frame.PTS = f.outputOffset + rescale(frame.PTS-f.inputOffset, in.TimeBase, out.TimeBase, f.rounding)
			f.captions.Take(frame)
			f.frames = append(f.frames, frame)
		}
		if len(f.frames) < 2 {
			status, pts := in.Status()
			if status == nil {
				return c.ForwardRequest()
			}
			f.finish(status, pts)
		}
	}
	if len(f.frames) == 0 {
		out.Finish(f.status, f.next)
		return nil
	}
	err := f.write(out)
	if out.Wanted() || in.Queued() > 0 || f.status != nil {
		c.SetReady()
	}
	return err
}

// finish saves the status of the input.
//
// Parameters:
//   - status: the status.
//   - pts: the time of the end, in the time base of the input.
func (f *fps) finish(status error, pts int64) {
	rounding := f.rounding
	if f.passLast {
		rounding = avutil.RoundUp
	}
	f.status = status
	f.lastTrimmed = f.startTime != noStart && f.lastInput < f.inputOffset && pts <= f.inputOffset
	f.end = rescale(pts, f.context.Inputs[0].TimeBase, f.context.Outputs[0].TimeBase, rounding)
}

// write sends the first frame, or removes it if the second frame is better for the next time.
//
// Parameters:
//   - out: the output.
func (f *fps) write(out *avfilter.Link) error {
	first := f.frames[0]
	if f.next == avutil.NoTimestamp {
		if first.PTS == avutil.NoTimestamp {
			f.drop()
			return nil
		}
		f.next = first.PTS
	}
	ended := f.status != nil && f.end <= f.next
	// If the input is only one frame without a duration, the output is also one frame.
	due := f.sent == 0 && f.repeated == 0 && !f.lastTrimmed && first.PTS == f.next && f.end == f.next
	if len(f.frames) == 2 && f.frames[1].PTS <= f.next || ended && !due {
		f.drop()
		return nil
	}
	frame := first.Share()
	f.captions.Give(frame)
	frame.PTS, frame.Duration = f.next, 1
	f.next++
	f.repeated++
	return out.Push(frame)
}
