// filters that measure a part of a filter graph
// Copyright (c) 2021 Paul B Mahol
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

// Ported to Go from libavfilter/f_bench.c and libavfilter/f_latency.c in FFmpeg 9.1.

package flow

import (
	"math"
	"strconv"
	"time"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	for _, v := range []variant{
		{"bench", "Benchmark part of a filtergraph.", avfilter.VideoPads},
		{"abench", "Benchmark part of a filtergraph.", avfilter.AudioPads},
	} {
		avfilter.Register(&avfilter.Descriptor{
			Name: v.name, Description: v.description, Options: []string{"action"},
			Inputs: v.pads, Outputs: v.pads, KeepsSamples: true,
			New: func(_ *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
				if o.NamedInt("action", 0, 0, 1, map[string]int{"start": 0, "stop": 1}) == 0 {
					return benchStart{}, nil
				}
				return &benchStop{span: newSpan()}, nil
			},
		})
	}
	for _, v := range []variant{
		{"latency", "Report video filtering latency.", avfilter.VideoPads},
		{"alatency", "Report audio filtering latency.", avfilter.AudioPads},
	} {
		avfilter.Register(&avfilter.Descriptor{
			Name: v.name, Description: v.description, Timeline: avfilter.InternalTimeline,
			Inputs: v.pads, Outputs: v.pads, KeepsSamples: true,
			New: func(c *avfilter.Context, _ *avutil.Options) (avfilter.Filter, error) {
				return &latency{span: newSpan(), context: c}, nil
			},
		})
	}
}

// span contains the smallest value and the largest value of a set.
type span struct{ min, max int64 }

// newSpan returns the span of an empty set.
func newSpan() span { return span{math.MaxInt64, math.MinInt64} }

// add puts a value into the set.
//
// Parameters:
//   - value: the value.
func (s *span) add(value int64) { s.min, s.max = min(s.min, value), max(s.max, value) }

// benchKey is the name of the metadata that contains the time of the start, in microseconds.
const benchKey = "lavfi.bench.start_time"

// benchStart writes the current time into each frame.
type benchStart struct{}

// AcceptsAllSizes tells the link that the size of the frames can change.
func (benchStart) AcceptsAllSizes() {}

// FilterFrame implements [avfilter.FrameFilter].
func (benchStart) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	frame.Metadata.Set(benchKey, strconv.FormatInt(time.Now().UnixMicro(), 10))
	return in.Dst.Outputs[0].Push(frame)
}

// benchStop shows the durations between the filter benchStart and this filter.
type benchStop struct {
	span
	sum, count int64 // The durations are in microseconds.
}

// AcceptsAllSizes tells the link that the size of the frames can change.
func (*benchStop) AcceptsAllSizes() {}

// FilterFrame implements [avfilter.FrameFilter].
func (b *benchStop) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	value, _ := frame.Metadata.Get(benchKey)
	if start, err := strconv.ParseInt(value, 0, 64); err == nil {
		duration := time.Now().UnixMicro() - start
		b.add(duration)
		b.sum += duration
		b.count++
		seconds := func(microseconds int64) float64 { return float64(microseconds) / 1e6 }
		in.Dst.Log("t:%f avg:%f max:%f min:%f", seconds(duration), seconds(b.sum/b.count), seconds(b.max), seconds(b.min))
	}
	frame.Metadata.Delete(benchKey)
	return in.Dst.Outputs[0].Push(frame)
}

// latency counts the frames or the audio samples that the filter before it keeps.
type latency struct {
	span
	context *avfilter.Context
}

// AcceptsAllSizes tells the link that the size of the frames can change.
func (*latency) AcceptsAllSizes() {}

// Activate implements [avfilter.Activator].
func (l *latency) Activate() error {
	in := l.context.Inputs[0]
	if previous := in.Src.Inputs; !l.context.Disabled && len(previous) > 0 && !l.context.Outputs[0].Closed() {
		kept := previous[0].FramesIn - in.FramesOut
		if previous[0].Type == avutil.MediaAudio {
			kept = previous[0].SamplesIn - in.SamplesOut
		}
		if kept > 0 {
			l.add(kept)
		}
	}
	return l.context.Step(func(frame *avutil.Frame) (*avutil.Frame, error) { return frame, nil }, nil)
}

// Close implements [avfilter.Closer]. It shows the results.
func (l *latency) Close() {
	if l.min <= l.max {
		l.context.Log("Min latency: %d", l.min)
		l.context.Log("Max latency: %d", l.max)
	}
}
