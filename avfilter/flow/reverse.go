// filters that reverse a clip
// Copyright (c) 2015 Derek Buitenhuis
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

// Ported to Go from libavfilter/f_reverse.c in FFmpeg 9.1.

package flow

import (
	"io"
	"slices"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "reverse", Description: "Reverse a clip.",
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads, KeepsSamples: true,
		New: func(c *avfilter.Context, _ *avutil.Options) (avfilter.Filter, error) {
			return &reverse{context: c, prepare: func(*avutil.Frame) error { return nil }}, nil
		},
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "areverse", Description: "Reverse an audio clip.",
		Inputs: avfilter.AudioPads, Outputs: avfilter.AudioPads,
		New: func(c *avfilter.Context, _ *avutil.Options) (avfilter.Filter, error) {
			r := &reverse{context: c}
			r.prepare = r.reverseSamples
			return r, nil
		},
	})
}

// interval is the time of a frame.
type interval struct{ pts, duration int64 }

// reverse keeps all frames. At the end of the input it sends them in the opposite order.
type reverse struct {
	context *avfilter.Context
	frames  []*avutil.Frame
	times   []interval // The times of the frames that the filter did not send, in the usual order.
	offset  int64      // The filter for audio subtracts this from the times.
	prepare func(frame *avutil.Frame) error
}

// AcceptsAllSizes tells the link that the size of the frames can change.
func (r *reverse) AcceptsAllSizes() {}

// Close implements [avfilter.Closer].
func (r *reverse) Close() {
	for _, frame := range r.frames {
		frame.Release()
	}
	r.frames = nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (r *reverse) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	r.frames = append(r.frames, frame)
	r.times = append(r.times, interval{frame.PTS, frame.Duration})
	return nil
}

// RequestFrame implements [avfilter.Requester].
func (r *reverse) RequestFrame(out *avfilter.Link) error {
	err := r.context.Inputs[0].RequestFrame()
	last := len(r.frames) - 1
	if err != io.EOF || last < 0 {
		return err
	}
	frame := r.frames[last]
	r.frames = r.frames[:last]
	frame.PTS, frame.Duration = r.times[0].pts, r.times[0].duration
	if err := r.prepare(frame); err != nil {
		frame.Release()
		return err
	}
	r.times = r.times[1:]
	return out.Push(frame)
}

// reverseSamples changes the order of the samples in a frame. The frames can have different lengths. Thus the function
// also corrects the time.
//
// Parameters:
//   - frame: the frame. It has the time of a different frame.
func (r *reverse) reverseSamples(frame *avutil.Frame) error {
	frame.PTS -= r.offset
	if len(r.times) > 1 {
		r.offset += r.times[1].pts - r.times[0].pts - int64(frame.Samples)
	}
	if err := frame.MakeWritable(); err != nil {
		return err
	}
	_, step := frame.SampleFormat.Planes(frame.Layout.Channels)
	size := step * frame.SampleFormat.Size()
	for _, plane := range frame.Data {
		plane = plane[:frame.Samples*size]
		switch size {
		case 1:
			slices.Reverse(plane)
		case 2:
			slices.Reverse(avutil.View[uint16](plane))
		case 4:
			slices.Reverse(avutil.View[uint32](plane))
		case 8:
			slices.Reverse(avutil.View[uint64](plane))
		default:
			swap := make([]byte, size)
			for i, j := 0, len(plane)-size; i < j; i, j = i+size, j-size {
				copy(swap, plane[i:])
				copy(plane[i:], plane[j:][:size])
				copy(plane[j:], swap)
			}
		}
	}
	return nil
}
