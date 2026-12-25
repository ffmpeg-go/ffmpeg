// audio conversion
// Copyright (c) 2006 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libswresample/audioconvert.c in FFmpeg 9.1.

// Package swresample converts audio samples.
//
// Phase 1 of the port contains the conversion of the sample format. The conversion of the sample rate and of
// the channels comes later.
package swresample

import (
	"fmt"

	"github.com/ffmpeg-go/ffmpeg/avutil"
)

// Converter changes the sample format of audio frames.
type Converter struct {
	out     avutil.SampleFormat
	in      avutil.SampleFormat
	convert conversion
}

// NewConverter makes a converter.
//
// Parameters:
//   - out: the format of the new frames.
//   - in: the format of the frames that go into the converter.
func NewConverter(out, in avutil.SampleFormat) (*Converter, error) {
	table := conversions[formatPair{out.Packed(), in.Packed()}]
	if table == nil {
		return nil, fmt.Errorf("conversion from sample format %s to %s: %w", in, out, avutil.ErrUnsupported)
	}
	return &Converter{out, in, table.Best}, nil
}

// Convert makes a frame with the new format. It gives dst new memory.
//
// Parameters:
//   - dst: the new frame. Its old contents are lost.
//   - src: the frame to convert.
func (c *Converter) Convert(dst, src *avutil.Frame) error {
	if src.SampleFormat != c.in {
		return fmt.Errorf("change of the sample format from %s to %s: %w", c.in, src.SampleFormat, avutil.ErrUnsupported)
	}
	dst.PTS, dst.Duration = src.PTS, src.Duration
	dst.SampleFormat, dst.SampleRate, dst.Layout, dst.Samples = c.out, src.SampleRate, src.Layout, src.Samples
	dst.AllocateAudio()
	if c.out.Planar() == c.in.Planar() {
		for p := range dst.Data {
			c.convert(dst.Data[p], src.Data[p], 1, 1)
		}
		return nil
	}
	channels := src.Layout.Channels
	for ch := range channels {
		out, outStep := channel(dst, ch)
		in, inStep := channel(src, ch)
		c.convert(out, in, outStep, inStep)
	}
	return nil
}

// channel returns the bytes from the first sample of a channel, and the distance between its samples.
//
// Parameters:
//   - f: the frame.
//   - ch: the number of the channel.
func channel(f *avutil.Frame, ch int) (data []byte, step int) {
	if f.SampleFormat.Planar() {
		return f.Data[ch], 1
	}
	if f.Samples == 0 {
		return nil, 1
	}
	return f.Data[0][ch*f.SampleFormat.Size():], f.Layout.Channels
}
