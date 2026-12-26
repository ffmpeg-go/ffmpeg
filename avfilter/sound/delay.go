// Filter that delays channels
// Copyright (c) 2013 Paul B Mahol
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

// Ported to Go from libavfilter/af_adelay.c in FFmpeg 9.1.

package sound

import (
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/ffmpeg-go/ffmpeg/avfilter"
	"github.com/ffmpeg-go/ffmpeg/avutil"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "adelay", Description: "Delay one or more audio channels.", Options: []string{"delays", "all"},
		Inputs: avfilter.AudioPads, Outputs: avfilter.AudioPads, Timeline: avfilter.InternalTimeline, New: newDelay,
	})
}

// maxSilence is the largest number of samples in a frame of silence.
const maxSilence = 2048

// delay adds a different quantity of silence before each channel.
type delay struct {
	context *avfilter.Context
	texts   []string // The delay of each channel.
	all     bool     // Use the last delay for the other channels.
	lines   []delayLine
	padding int64 // The silence for all channels that the filter did not send yet, in samples.
	offset  int64 // The time of this silence, in the time base of the input.
	tail    int64 // The largest delay of a channel after the padding, in samples.
	ended   bool
	next    int64 // The time of the next frame.
}

// delayLine keeps the last samples of a channel.
type delayLine struct {
	samples []byte
	start   int // The position of the oldest sample.
}

// exchange writes the oldest samples to dst and keeps the samples in src.
//
// Parameters:
//   - dst, src: the samples. The lengths are equal.
func (l *delayLine) exchange(dst, src []byte) {
	if len(l.samples) == 0 {
		copy(dst, src)
		return
	}
	for len(src) > 0 {
		part := l.samples[l.start:]
		n := copy(dst, part)
		copy(part, src[:n])
		dst, src = dst[n:], src[n:]
		if l.start += n; l.start == len(l.samples) {
			l.start = 0
		}
	}
}

// newDelay makes the filter.
func newDelay(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	texts := strings.FieldsFunc(o.String("delays", ""), func(r rune) bool { return r == '|' })
	return &delay{context: c, texts: texts, all: o.Bool("all", false), next: avutil.NoTimestamp}, nil
}

// Negotiate implements [avfilter.Negotiator].
func (d *delay) Negotiate() error {
	d.context.SetCommon(avfilter.Formats{SampleFormats: avfilter.NewList(avutil.SampleU8Planar, avutil.SampleS16Planar,
		avutil.SampleS32Planar, avutil.SampleFloatPlanar, avutil.SampleDoublePlanar)})
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (d *delay) ConfigureInput(in *avfilter.Link) error {
	delays := make([]int64, in.Layout.Channels)
	for i := range delays {
		if i < len(d.texts) {
			var err error
			if delays[i], err = parseDelay(d.texts[i], in.SampleRate); err != nil {
				return err
			}
		} else if d.all && i > 0 {
			delays[i] = delays[i-1]
		}
	}
	d.padding, d.tail = slices.Min(delays), slices.Max(delays)-slices.Min(delays)
	if d.tail > math.MaxInt32 {
		return errors.New("the delay is too long")
	}
	d.offset = avutil.RescaleTime(d.padding, avutil.Rational{Num: 1, Den: in.SampleRate}, in.TimeBase)
	d.lines = make([]delayLine, len(delays))
	for i := range d.lines {
		d.lines[i].samples = make([]byte, int(delays[i]-d.padding)*in.SampleFormat.Size())
		in.SampleFormat.Silence(d.lines[i].samples)
	}
	return nil
}

// parseDelay reads a delay. The result is in samples.
//
// Parameters:
//   - text: the delay in milliseconds, in seconds with the suffix "s", or in samples with the suffix "S".
//   - rate: the sample rate.
func parseDelay(text string, rate int) (int64, error) {
	var samples float64
	var err error
	if number, ok := strings.CutSuffix(text, "S"); ok {
		var count int64
		count, err = strconv.ParseInt(number, 10, 64)
		samples = float64(count)
	} else {
		number, seconds := strings.CutSuffix(text, "s")
		samples, err = strconv.ParseFloat(number, 64)
		if samples *= float64(rate); !seconds {
			samples /= 1000
		}
	}
	if err != nil || !(samples >= 0 && samples < 1<<62) {
		return 0, fmt.Errorf("the delay %q is not valid", text)
	}
	return int64(samples), nil
}

// Activate implements [avfilter.Activator].
func (d *delay) Activate() error {
	c := d.context
	if c.StopIfClosed() {
		return nil
	}
	in, out := c.Inputs[0], c.Outputs[0]
	if d.padding > 0 {
		// The time of the silence is the time of the first frame.
		if d.next == avutil.NoTimestamp {
			first := in.Peek(0)
			if first == nil && !in.Closed() {
				return requestFor(out, in)
			}
			if first != nil {
				d.next = avutil.RescaleTime(first.PTS, in.TimeBase, out.TimeBase)
			}
		}
		return out.Push(d.silence(&d.padding))
	}
	if frame := in.Next(); frame != nil {
		return d.process(frame)
	}
	if status, pts := in.Status(); status == io.EOF && !d.ended {
		if d.ended = true; d.next == avutil.NoTimestamp {
			d.next = avutil.RescaleTime(pts, in.TimeBase, out.TimeBase)
		}
	}
	switch {
	case !d.ended:
		return requestFor(out, in)
	case d.tail > 0:
		return d.process(d.silence(&d.tail))
	}
	out.Finish(io.EOF, d.next)
	return nil
}

// silence returns a frame without sound and updates the time.
//
// Parameters:
//   - remaining: the number of samples that are necessary. The function decreases it.
func (d *delay) silence(remaining *int64) *avutil.Frame {
	frame := d.context.Outputs[0].NewAudioFrame(int(min(*remaining, maxSilence)))
	*remaining -= int64(frame.Samples)
	for _, plane := range frame.Data {
		frame.SampleFormat.Silence(plane)
	}
	frame.PTS = d.next
	d.advance(frame.Samples)
	return frame
}

// advance updates the time of the next frame.
//
// Parameters:
//   - samples: the number of samples in the present frame.
func (d *delay) advance(samples int) {
	out := d.context.Outputs[0]
	d.next += avutil.RescaleTime(int64(samples), avutil.Rational{Num: 1, Den: out.SampleRate}, out.TimeBase)
}

// process delays the channels of a frame and sends it.
//
// Parameters:
//   - frame: the frame.
func (d *delay) process(frame *avutil.Frame) error {
	out := d.context.Outputs[0]
	if d.context.Disabled || len(d.texts) == 0 {
		return out.Push(frame)
	}
	defer frame.Release()
	result := out.NewAudioFrame(frame.Samples)
	result.CopyProperties(frame)
	size := frame.Samples * frame.SampleFormat.Size()
	for i := range d.lines {
		d.lines[i].exchange(result.Data[i][:size], frame.Data[i][:size])
	}
	d.next = avutil.RescaleTime(frame.PTS, d.context.Inputs[0].TimeBase, out.TimeBase)
	result.PTS = d.next + d.offset
	d.advance(frame.Samples)
	return out.Push(result)
}
