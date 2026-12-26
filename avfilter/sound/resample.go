// audio resampling filter
// Copyright (c) 2011 Stefano Sabatini
// Copyright (c) 2011 Mina Nagy Zaki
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

// Ported to Go from libavfilter/af_aresample.c in FFmpeg 9.1.

package sound

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/swresample"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "aresample", Description: "Resample audio data.",
		Options: append([]string{"sample_rate", "osr", "osf", "ochl"}, swresample.OptionNames...), Unnamed: 1,
		Aliases: map[string]string{"out_sample_rate": "osr", "out_sample_fmt": "osf", "out_chlayout": "ochl"},
		Inputs:  avfilter.AudioPads, Outputs: avfilter.AudioPads, New: newResample,
	})
}

// resample changes the rate, the format and the channels of the audio.
type resample struct {
	context   *avfilter.Context
	options   swresample.Options
	output    swresample.Format // The format from the user. Each part can be zero.
	converter *swresample.Context
	lastPTS   int64
}

// newResample makes the filter aresample.
func newResample(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	rate := o.Int("osr", 0, 0, math.MaxInt32)
	if first := o.Int("sample_rate", 0, 0, math.MaxInt32); first > 0 {
		rate = first
	}
	return &resample{context: c, options: swresample.ParseOptions(o), lastPTS: avutil.NoTimestamp, output: swresample.Format{
		Sample: avutil.Option(o, "osf", avutil.SampleNone, avutil.ParseSampleFormat),
		Rate:   rate,
		Layout: avutil.Option(o, "ochl", avutil.ChannelLayout{}, avutil.ParseLayout),
	}}, nil
}

// Negotiate implements [avfilter.Negotiator].
func (r *resample) Negotiate() error {
	out := avfilter.AnyAudio()
	if r.output.Sample != avutil.SampleNone {
		out.SampleFormats = avfilter.NewList(r.output.Sample)
	}
	if r.output.Rate > 0 {
		out.Rates = avfilter.NewList(r.output.Rate)
	}
	if r.output.Layout.Channels > 0 {
		out.Layouts = avfilter.NewList(r.output.Layout)
	}
	r.context.Inputs[0].To, r.context.Outputs[0].From = avfilter.AnyAudio(), out
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (r *resample) ConfigureOutput(out *avfilter.Link) (err error) {
	in := r.context.Inputs[0]
	options := r.mixOptions(in, out)
	r.converter, err = swresample.New(
		swresample.Format{Sample: out.SampleFormat, Rate: out.SampleRate, Layout: out.Layout},
		swresample.Format{Sample: in.SampleFormat, Rate: in.SampleRate, Layout: in.Layout}, in.TimeBase, options)
	out.TimeBase = avutil.Rational{Num: 1, Den: out.SampleRate}
	return err
}

// mixOptions returns the options of the converter with the levels that the maker of the stream wants. It also changes the
// information about the output to agree with the new channels.
//
// Parameters:
//   - in: the input.
//   - out: the output.
func (r *resample) mixOptions(in, out *avfilter.Link) swresample.Options {
	options := r.options
	encoding := avutil.MatrixEncodingNone
	m, found := avutil.FindFrameData[avutil.DownmixMatrix](in.SideData)
	if found && m.Channels == in.Layout.Channels && out.Layout == avutil.Stereo {
		options.Matrix = [][]float64{m.Levels[0][:m.Channels], m.Levels[1][:m.Channels]}
		if m.Type == avutil.DownmixLtRt {
			encoding = avutil.MatrixEncodingDolby
		}
	}
	if info, found := avutil.FindFrameData[avutil.DownmixInfo](in.SideData); found {
		center, surround := info.Center, info.Surround
		// The levels and the method for a surround decoder are only for a stereo output.
		if info.Preferred >= avutil.DownmixLtRt && out.Layout == avutil.Stereo {
			center, surround = info.CenterLtRt, info.SurroundLtRt
			if encoding = avutil.MatrixEncodingDolby; info.Preferred == avutil.DownmixDPLII {
				encoding = avutil.MatrixEncodingDPLII
			}
		}
		options.CenterMixLevel, options.SurroundMixLevel = float32(center), float32(surround)
		options.LFEMixLevel, options.MatrixEncoding = float32(info.LowFrequency), encoding
	}
	if in.Layout != out.Layout {
		out.SideData = out.SideData.WithoutChannels()
		if encoding != avutil.MatrixEncodingNone {
			out.SideData = avutil.SetFrameData(out.SideData, encoding)
		}
	}
	return options
}

// Activate implements [avfilter.Activator].
func (r *resample) Activate() error {
	c := r.context
	if c.StopIfClosed() {
		return nil
	}
	in, out := c.Inputs[0], c.Outputs[0]
	// send sends a frame. The link can have a layout without positions, but the converter always gives positions.
	send := func(frame *avutil.Frame) error {
		frame.Layout = out.Layout
		return out.Push(frame)
	}
	for frame := in.Next(); frame != nil; frame = in.Next() {
		result := &avutil.Frame{}
		err := r.converter.Convert(result, frame)
		pts, duration := result.PTS, result.Duration
		result.CopyProperties(frame) // The converter removes all the properties, but only the times are different.
		result.PTS, result.Duration = pts, duration
		if in.Layout != out.Layout {
			result.SideData = result.SideData.WithoutChannels()
		}
		frame.Release()
		if err != nil {
			return err
		}
		if result.PTS != avutil.NoTimestamp {
			r.lastPTS = result.PTS
		}
		if result.Samples > 0 {
			return send(result)
		}
	}
	status, _ := in.Status()
	if status == nil {
		return c.ForwardRequest()
	}
	result := &avutil.Frame{}
	if err := r.converter.Convert(result, nil); err != nil {
		return err
	}
	if result.Samples > 0 {
		if err := send(result); err != nil {
			return err
		}
	}
	out.Finish(status, r.lastPTS) // FFmpeg also does not add the length of the last frame.
	return nil
}
