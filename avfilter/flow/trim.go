// continuous section selection
// Copyright (c) 2012 Anton Khirnov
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

// Ported to Go from libavfilter/trim.c in FFmpeg 9.1.

package flow

import (
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	options := func(last ...string) []string {
		return append([]string{"start", "end", "start_pts", "end_pts", "duration"}, last...)
	}
	aliases := map[string]string{"starti": "start", "endi": "end", "durationi": "duration"}
	avfilter.Register(&avfilter.Descriptor{
		Name: "trim", Description: "Pick one continuous section from the input, drop the rest.",
		Options: options("start_frame", "end_frame"), Aliases: aliases,
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads, KeepsSamples: true, New: newTrim,
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "atrim", Description: "Pick one continuous section from the input, drop the rest.",
		Options: options("start_sample", "end_sample"), Aliases: aliases,
		Inputs: avfilter.AudioPads, Outputs: avfilter.AudioPads, KeepsSamples: true, New: newTrim,
	})
}

// trim sends only a section of the input. If the user gives several limits, the section is as long as possible.
type trim struct {
	allSizes
	context *avfilter.Context

	startTime, endTime, duration int64 // In microseconds. The value math.MaxInt64 shows that there is no limit.

	// These times are in the time base of the input for video, and in samples for audio.
	startPTS, endPTS, length int64

	startCount, endCount int64 // The numbers of the first frame or sample in the section and after it.
	count                int64 // The number of frames or samples before the current frame.
	firstPTS             int64
	nextPTS              int64
}

// newTrim makes the filters trim and atrim.
func newTrim(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	start, end := "start_frame", "end_frame"
	if c.Type.Name == "atrim" {
		start, end = "start_sample", "end_sample"
	}
	return &trim{
		context: c, firstPTS: avutil.NoTimestamp,
		startTime:  o.Duration("start", math.MaxInt64),
		endTime:    o.Duration("end", math.MaxInt64),
		duration:   o.Duration("duration", 0),
		startPTS:   int64(o.Int("start_pts", avutil.NoTimestamp, math.MinInt64, math.MaxInt64)),
		endPTS:     int64(o.Int("end_pts", avutil.NoTimestamp, math.MinInt64, math.MaxInt64)),
		startCount: int64(o.Int(start, -1, -1, math.MaxInt64)),
		endCount:   int64(o.Int(end, math.MaxInt64, 0, math.MaxInt64)),
	}, nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (t *trim) ConfigureInput(in *avfilter.Link) error {
	timeBase := in.TimeBase
	if in.Type == avutil.MediaAudio {
		timeBase = avutil.Rational{Num: 1, Den: in.SampleRate}
	}
	if t.startTime != math.MaxInt64 {
		pts := avutil.RescaleTime(t.startTime, avutil.Microseconds, timeBase)
		if t.startPTS == avutil.NoTimestamp || pts < t.startPTS {
			t.startPTS = pts
		}
	}
	if t.endTime != math.MaxInt64 {
		pts := avutil.RescaleTime(t.endTime, avutil.Microseconds, timeBase)
		if t.endPTS == avutil.NoTimestamp || pts > t.endPTS {
			t.endPTS = pts
		}
	}
	t.length = avutil.RescaleTime(t.duration, avutil.Microseconds, timeBase)
	return nil
}

// Activate implements [avfilter.Activator].
func (t *trim) Activate() error {
	if t.context.Inputs[0].Type == avutil.MediaAudio {
		return t.context.Step(t.selectSamples, nil)
	}
	return t.context.Step(t.selectFrame, nil)
}

// stop ends the section.
//
// Parameters:
//   - frame: the first frame after the section.
func (t *trim) stop(frame *avutil.Frame) {
	t.context.Inputs[0].Close()
	t.context.Outputs[0].Finish(io.EOF, frame.PTS)
}

// selectFrame returns the frame if it is in the section.
func (t *trim) selectFrame(frame *avutil.Frame) (*avutil.Frame, error) {
	number, pts := t.count, frame.PTS
	t.count++
	known := pts != avutil.NoTimestamp
	if t.startCount >= 0 || t.startPTS != avutil.NoTimestamp {
		if !(t.startCount >= 0 && number >= t.startCount || t.startPTS != avutil.NoTimestamp && known && pts >= t.startPTS) {
			frame.Release()
			return nil, nil
		}
	}
	if t.firstPTS == avutil.NoTimestamp {
		t.firstPTS = pts
	}
	if t.endCount != math.MaxInt64 || t.endPTS != avutil.NoTimestamp || t.length != 0 {
		if !(t.endCount != math.MaxInt64 && number < t.endCount || t.endPTS != avutil.NoTimestamp && known && pts < t.endPTS ||
			t.length != 0 && known && pts-t.firstPTS < t.length) {
			t.stop(frame)
			frame.Release()
			return nil, nil
		}
	}
	return frame, nil
}

// selectSamples returns the part of an audio frame that is in the section.
func (t *trim) selectSamples(frame *avutil.Frame) (*avutil.Frame, error) {
	timeBase, samples := t.context.Inputs[0].TimeBase, int64(frame.Samples)
	pts := t.nextPTS
	if frame.PTS != avutil.NoTimestamp {
		pts = avutil.RescaleTime(frame.PTS, timeBase, avutil.Rational{Num: 1, Den: frame.SampleRate})
	}
	t.nextPTS = pts + samples
	before := t.count
	t.count += samples

	first, last := int64(0), samples
	if t.startCount >= 0 || t.startPTS != avutil.NoTimestamp {
		first = samples
		if t.startCount >= 0 {
			first = min(first, t.startCount-before)
		}
		if t.startPTS != avutil.NoTimestamp {
			first = min(first, t.startPTS-pts)
		}
		if first >= samples {
			frame.Release()
			return nil, nil
		}
	}
	if t.firstPTS == avutil.NoTimestamp {
		t.firstPTS = pts + first
	}
	if t.endCount != math.MaxInt64 || t.endPTS != avutil.NoTimestamp || t.length != 0 {
		last = 0
		if t.endCount != math.MaxInt64 {
			last = max(last, t.endCount-before)
		}
		if t.endPTS != avutil.NoTimestamp {
			last = max(last, t.endPTS-pts)
		}
		if t.length != 0 {
			last = max(last, t.firstPTS+t.length-pts)
		}
		if last <= 0 {
			t.stop(frame)
			frame.Release()
			return nil, nil
		}
	}
	first, last = max(first, 0), min(last, samples)
	if first >= last {
		frame.Release()
		return nil, nil
	}
	frame.Trim(int(first), int(last-first), timeBase)
	return frame, nil
}
