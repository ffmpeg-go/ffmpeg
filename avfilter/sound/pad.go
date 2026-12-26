// Filter that adds silence to the end of the audio
// Copyright (c) 2012 Michael Niedermayer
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

// Ported to Go from libavfilter/af_apad.c in FFmpeg 9.1.

package sound

import (
	"errors"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "apad", Description: "Pad audio with silence.",
		Options: []string{"packet_size", "pad_len", "whole_len", "pad_dur", "whole_dur"},
		Inputs:  avfilter.AudioPads, Outputs: avfilter.AudioPads, Timeline: avfilter.InternalTimeline, New: newPad,
	})
}

// pad adds silence after the last frame.
type pad struct {
	context        *avfilter.Context
	packetSize     int
	length, whole  int64 // The numbers of samples to add, and in the full output. A negative number is not a limit.
	lengthDuration int64 // The same limits in microseconds.
	wholeDuration  int64
	atInput        bool  // The input is at its end.
	next           int64 // The time of the next frame.
}

// newPad makes the filter.
//
// Parameters:
//   - c: the filter context.
//   - o: the options.
func newPad(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	p := &pad{
		context: c, packetSize: o.Int("packet_size", 4096, 0, math.MaxInt32), next: avutil.NoTimestamp,
		length: int64(o.Int("pad_len", -1, -1, math.MaxInt64)), whole: int64(o.Int("whole_len", -1, -1, math.MaxInt64)),
		lengthDuration: o.Duration("pad_dur", -1), wholeDuration: o.Duration("whole_dur", -1),
	}
	if p.length >= 0 && p.whole >= 0 {
		return nil, errors.New("only one of the options pad_len and whole_len is possible")
	}
	return p, nil
}

// ConfigureOutput converts the limits to samples.
func (p *pad) ConfigureOutput(out *avfilter.Link) error {
	if p.lengthDuration >= 0 {
		p.length = avutil.Rescale(p.lengthDuration, int64(out.SampleRate), 1_000_000, avutil.RoundNearest)
	}
	if p.wholeDuration >= 0 {
		p.whole = avutil.Rescale(p.wholeDuration, int64(out.SampleRate), 1_000_000, avutil.RoundNearest)
	}
	return nil
}

// Activate sends the frames of the input, and then the silence.
func (p *pad) Activate() error {
	c := p.context
	if c.StopIfClosed() {
		return nil
	}
	in, out := c.Inputs[0], c.Outputs[0]
	if !p.atInput {
		if frame := in.Next(); frame != nil {
			p.whole = max(p.whole-int64(frame.Samples), min(p.whole, 0))
			p.next = frame.PTS + p.duration(in, frame.Samples)
			return out.Push(frame)
		}
		status, _ := in.Status()
		if p.atInput = status == io.EOF; !p.atInput {
			return c.ForwardRequest()
		}
	}
	return p.addSilence(out)
}

// duration converts a number of samples to the time base of a link.
//
// Parameters:
//   - l: the link.
//   - samples: the number.
func (p *pad) duration(l *avfilter.Link, samples int) int64 {
	return avutil.RescaleTime(int64(samples), avutil.Rational{Num: 1, Den: l.SampleRate}, l.TimeBase)
}

// addSilence sends one frame with silence, or the end of the stream.
//
// Parameters:
//   - out: the output.
func (p *pad) addSilence(out *avfilter.Link) error {
	if p.context.Disabled {
		return nil
	}
	if p.length < 0 && p.whole >= 0 {
		p.length = p.whole
	}
	count := p.packetSize
	if p.length >= 0 {
		count = int(min(int64(count), p.length))
		p.length -= int64(count)
	}
	if count == 0 {
		out.Finish(io.EOF, p.next)
		return nil
	}
	frame := out.NewAudioFrame(count)
	for _, plane := range frame.Data {
		frame.SampleFormat.Silence(plane)
	}
	frame.PTS = p.next
	if p.next != avutil.NoTimestamp {
		p.next += p.duration(out, count)
	}
	return out.Push(frame)
}
