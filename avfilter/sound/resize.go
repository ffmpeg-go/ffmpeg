// Filters that change the sample rate and the size of the frames without a change of the samples
// Copyright (c) 2013 Nicolas George
// Copyright (c) 2012 Andrey Utkin
// Copyright (c) 2012 Stefano Sabatini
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

// Ported to Go from libavfilter/af_asetrate.c and libavfilter/af_asetnsamples.c in FFmpeg 9.1.

package sound

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "asetrate", Description: "Change the sample rate without altering the data.",
		Options: []string{"sample_rate"}, Aliases: map[string]string{"r": "sample_rate"},
		Inputs: avfilter.AudioPads, Outputs: avfilter.AudioPads, KeepsSamples: true,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &setRate{context: c, rate: o.Int("sample_rate", 44100, 1, math.MaxInt32)}, nil
		},
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "asetnsamples", Description: "Set the number of samples for each output audio frames.",
		Commands: avfilter.AllOptions,
		Options:  []string{"nb_out_samples", "pad"}, Aliases: map[string]string{"n": "nb_out_samples", "p": "pad"},
		Inputs: avfilter.AudioPads, Outputs: avfilter.AudioPads, Timeline: avfilter.InternalTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &setSamples{context: c, samples: o.Int("nb_out_samples", 1024, 1, math.MaxInt32), pad: o.Bool("pad", true)}, nil
		},
	})
}

// setRate changes the sample rate in the properties of the frames.
type setRate struct {
	context *avfilter.Context
	rate    int
	rescale bool // The time base does not agree with the sample rate.
}

// Negotiate implements [avfilter.Negotiator].
func (s *setRate) Negotiate() error {
	s.context.Inputs[0].To.Rates, s.context.Outputs[0].From.Rates = avfilter.AnyRate(), avfilter.NewList(s.rate)
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (s *setRate) ConfigureOutput(out *avfilter.Link) error {
	in := s.context.Inputs[0]
	s.rescale = in.TimeBase != avutil.Rational{Num: 1, Den: in.SampleRate}
	if !s.rescale {
		out.TimeBase = avutil.Rational{Num: 1, Den: out.SampleRate}
	}
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (s *setRate) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	frame.SampleRate = s.rate
	if s.rescale {
		frame.PTS = avutil.Rescale(frame.PTS, int64(in.SampleRate), int64(s.rate), avutil.RoundNearest)
	}
	return s.context.Outputs[0].Push(frame)
}

// setSamples makes frames with a constant number of samples.
type setSamples struct {
	context *avfilter.Context
	samples int
	pad     bool // Add silence to the last frame.
}

// Activate implements [avfilter.Activator].
func (s *setSamples) Activate() error {
	c := s.context
	if c.StopIfClosed() {
		return nil
	}
	in, out := c.Inputs[0], c.Outputs[0]
	if c.Disabled {
		if frame := in.Next(); frame != nil {
			return out.Push(frame)
		}
	} else if frame := in.NextSamples(s.samples, s.samples); frame != nil {
		if !s.pad || c.Disabled || frame.Samples >= s.samples {
			return out.Push(frame)
		}
		return out.Push(s.fill(frame))
	}
	if status, pts := in.Status(); status != nil {
		out.Finish(status, pts)
		return nil
	}
	if in.QueuedSamples() >= s.samples {
		c.SetReady()
		return nil
	}
	return c.ForwardRequest()
}

// fill adds silence to a short frame.
//
// Parameters:
//   - frame: the frame. The function releases it.
func (s *setSamples) fill(frame *avutil.Frame) *avutil.Frame {
	defer frame.Release()
	result := s.context.Outputs[0].NewAudioFrame(s.samples)
	result.CopyProperties(frame)
	_, step := frame.SampleFormat.Planes(frame.Layout.Channels)
	size := frame.Samples * step * frame.SampleFormat.Size()
	for p, plane := range result.Data {
		copy(plane, frame.Data[p][:size])
		frame.SampleFormat.Silence(plane[size:])
	}
	return result
}
