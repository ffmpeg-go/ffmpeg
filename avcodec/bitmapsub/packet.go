// The parts that the decoders for image subtitles share
// Copyright (c) 2001, 2002, 2003 Fabrice Bellard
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

// Ported to Go from libavcodec/decode.c and libavutil/colorspace.h in FFmpeg 9.1.

package bitmapsub

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// format has the format of the stream of a decoder.
type format struct{ stream avcodec.Parameters }

// Parameters implements [avcodec.Decoder].
func (f *format) Parameters() *avcodec.Parameters { return &f.stream }

// setSize changes the size of the video to which a subtitle belongs. If the size is not possible, the function removes it.
//
// Parameters:
//   - width, height: the size in pixels.
func (f *format) setSize(width, height int) error {
	err := avutil.CheckImageSize(width, height)
	if err != nil {
		width, height = 0, 0
	}
	f.stream.Width, f.stream.Height = width, height
	return err
}

// packetReader is a decoder that makes one subtitle or no subtitle from a packet.
type packetReader interface {
	Parameters() *avcodec.Parameters
	// read decodes a packet that is not empty. The result is nil if there is no subtitle.
	//
	// Parameters:
	//   - p: the packet.
	//   - start: the time of the packet in microseconds.
	read(p *avcodec.Packet, start int64) (*avutil.Frame, error)
}

// packetDecoder connects a [packetReader] to the interface of the decoders.
type packetDecoder struct{ packetReader }

// Decode implements [avcodec.Decoder].
func (d packetDecoder) Decode(p *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if p == nil || len(p.Data) == 0 {
		return nil
	}
	f, err := d.read(p, timeOf(p))
	if f == nil || err != nil {
		return err
	}
	return emit(f)
}

// registerDecoder adds a decoder.
//
// Parameters:
//   - name, longName: the names of the decoder.
//   - id: the codec.
//   - create: makes the decoder.
//   - options: the names of the options.
func registerDecoder(name, longName string, id avcodec.ID,
	create func(f format, options *avutil.Options) (packetReader, error), options ...string) {
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{
		Descriptor: avcodec.Descriptor{Name: name, LongName: longName, ID: id, Type: avcodec.Subtitle, Options: options},
		New: func(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
			reader, err := create(format{*stream}, options)
			if err != nil {
				return nil, err
			}
			return packetDecoder{reader}, nil
		},
	})
}

// forcedOnly is the name of the option that removes the subtitles that a player does not have to show.
const forcedOnly = "forced_subs_only"

// matrix has the factors for the conversion of a color to red, green and blue.
type matrix struct{ red, greenBlue, greenRed, blue int }

// standardMatrix and highMatrix are for standard television (BT.601) and for television with a high resolution (BT.709). The
// numbers have 10 bits after the binary point.
var (
	standardMatrix = matrix{red: 1634, greenBlue: 401, greenRed: 832, blue: 2066}
	highMatrix     = matrix{red: 1836, greenBlue: 218, greenRed: 546, blue: 2163}
)

// toRGB converts a color. Refer to the function [toRGB], which has a different precision.
//
// Parameters:
//   - y, cb, cr: the color.
func (m *matrix) toRGB(y, cb, cr byte) uint32 {
	luma, blue, red := 1192*(int(y)-16)+1<<9, int(cb)-128, int(cr)-128
	channel := func(value int) uint32 { return uint32(min(max(value>>10, 0), 255)) }
	return channel(luma+m.red*red)<<16 | channel(luma-m.greenRed*red-m.greenBlue*blue)<<8 | channel(luma+m.blue*blue)
}
