// Frames of VP5 and VP6
// Copyright (C) 2006 Aurelien Jacobs <aurel@gnuage.org>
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

// Ported to Go from libavcodec/vp56.c in FFmpeg 9.1.

// Package vp6 decodes VP5 and VP6 video, also with an alpha channel.
package vp6

import (
	"runtime"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avcodec/picture"
	"github.com/ffmpeg-go/ffmpeg/avutil"
)

func init() {
	register("vp5", "On2 VP5", newVP5, true, false)
	register("vp6", "On2 VP6", newVP6, true, false)
	register("vp6f", "On2 VP6 (Flash version)", newVP6, false, false)
	register("vp6a", "On2 VP6 (Flash version, with alpha channel)", newVP6, false, true)
}

// register adds the decoder for one of the formats.
//
// Parameters:
//   - name, longName: the names of the decoder.
//   - newVersion: makes the parts that are different in the formats.
//   - isFlipped: the first row of a frame is the lowest one.
//   - hasAlpha: the packets also have an alpha channel.
func register(name, longName string, newVersion func() version, isFlipped, hasAlpha bool) {
	descriptor := avcodec.Descriptor{Name: name, LongName: longName, Options: []string{"skip_alpha"}}
	if hasAlpha {
		descriptor.Options = append(descriptor.Options, "threads")
	}
	picture.Register(descriptor, func(stream *avcodec.Parameters, options *avutil.Options) (picture.Reader, error) {
		d := &decoder{Base: picture.NewBase(stream), isFlipped: isFlipped, hasAlpha: hasAlpha}
		d.Stream.PixelFormat = avutil.PixelFormatYUV420P
		d.layers = []*layer{newLayer(d, newVersion(), false)}
		if skips := options.Bool("skip_alpha", false); hasAlpha && !skips {
			d.Stream.PixelFormat = avutil.PixelFormatYUVA420P
			d.layers = append(d.layers, newLayer(d, newVersion(), true))
			threads := options.NamedInt("threads", 0, 0, 1<<16, map[string]int{"auto": 0})
			d.parallel = threads > 1 || threads == 0 && runtime.GOMAXPROCS(0) > 1
		}
		return d, nil
	})
}

// decoder makes pictures from the packets of a stream.
type decoder struct {
	picture.Base
	isFlipped     bool
	hasAlpha      bool
	parallel      bool
	layers        []*layer // The colors, and the alpha channel if the user needs it.
	columns, rows int      // The size of a frame in macroblocks. It can be larger than the visible part.
}

// setSize changes the size of the frames.
//
// Parameters:
//   - columns, rows: the size in macroblocks.
//   - left, below: the number of columns and rows that are not visible.
func (d *decoder) setSize(columns, rows, left, below int) error {
	d.columns, d.rows = 0, 0
	if err := d.SetSize(16*columns, 16*rows); err != nil {
		return err
	}
	d.Stream.Width -= left
	d.Stream.Height -= below
	d.columns, d.rows = columns, rows
	return nil
}

// forgetSize makes sure that the next key frame starts the decoder again.
func (d *decoder) forgetSize() {
	d.columns, d.rows = 0, 0
	d.Stream.Width, d.Stream.Height = 0, 0
}

// Close implements [avcodec.Closer].
func (d *decoder) Close() {
	for _, l := range d.layers {
		l.keep(nil, true)
	}
}

// ReadPicture implements [picture.Reader].
func (d *decoder) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	data, size := packet.Data, len(packet.Data) // The size is that of the colors.
	if d.hasAlpha {
		if size < 3 {
			return nil, picture.Invalid("size of the packet")
		}
		size = int(data[0])<<16 | int(data[1])<<8 | int(data[2])
		if data = data[3:]; len(data) < size {
			return nil, picture.Invalid("size of the colors")
		}
	}
	colors := d.layers[0]
	isNew, err := colors.version.readHeader(colors, data, size)
	if err != nil {
		if isNew {
			d.forgetSize()
		}
		return nil, err
	}
	if isNew {
		d.Close()
	}
	f, err := d.NewBlockFrame(16*d.columns, 16*d.rows)
	if err != nil {
		if isNew {
			d.forgetSize()
		}
		return nil, err
	}
	defer f.Release()
	if isNew {
		for _, l := range d.layers {
			l.resize()
		}
	}
	if len(d.layers) > 1 {
		columns, rows, width, height := d.columns, d.rows, d.Stream.Width, d.Stream.Height
		alpha := d.layers[1]
		isNew, err := alpha.version.readHeader(alpha, data[size:], len(data)-size)
		if isNew {
			d.columns, d.rows, d.Stream.Width, d.Stream.Height = columns, rows, width, height
			return nil, picture.Invalid("size of the alpha channel")
		}
		if err != nil {
			return nil, err
		}
	}
	return d.decode(f)
}

// decode makes the pixels of a frame. It returns the part that is visible.
//
// Parameters:
//   - f: the frame.
func (d *decoder) decode(f *avutil.Frame) (*avutil.Frame, error) {
	colors := d.layers[0]
	f.Key, f.Picture = colors.isKey, avutil.PictureP
	if colors.isKey {
		f.Picture = avutil.PictureI
	}
	done := make(chan struct{})
	if d.parallel {
		go func() {
			d.layers[1].decode(f)
			close(done)
		}()
	}
	isCorrect := colors.decode(f)
	if d.parallel {
		<-done
	} else if len(d.layers) > 1 {
		d.layers[1].decode(f)
	}
	if !isCorrect {
		return nil, picture.Invalid("end of the coefficients")
	}
	f.Interlaced = colors.hasFields
	if d.isFlipped {
		return d.flip(f)
	}
	out := f.Share()
	out.Width, out.Height = d.Stream.Width, d.Stream.Height
	return out, nil
}

// flip returns a frame with the opposite sequence of rows.
//
// Parameters:
//   - f: the frame.
func (d *decoder) flip(f *avutil.Frame) (*avutil.Frame, error) {
	out, err := d.NewFrame()
	if err != nil {
		return nil, err
	}
	out.Key, out.Picture, out.Interlaced = f.Key, f.Picture, f.Interlaced
	descriptor := out.PixelFormat.Descriptor()
	for plane := range descriptor.Planes() {
		rows := descriptor.PlaneHeight(plane, f.Height)
		for y := range descriptor.PlaneHeight(plane, out.Height) {
			copy(picture.Row(out, plane, y), picture.Row(f, plane, rows-1-y))
		}
	}
	return out, nil
}
