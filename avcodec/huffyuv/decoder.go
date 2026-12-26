// Decoder for HuffYUV
// Copyright (c) 2002-2014 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/huffyuvdec.c in FFmpeg 9.1.

// Package huffyuv contains the decoders for HuffYUV, for its FFmpeg variant and for HuffYUV MT.
package huffyuv

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/losslessvideo"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	for name, longName := range map[string]string{
		"huffyuv": "Huffyuv / HuffYUV",
		"ffvhuff": "Huffyuv FFmpeg variant",
		"hymt":    "HuffYUV MT",
	} {
		hasSlices := name == "hymt"
		picture.Register(avcodec.Descriptor{Name: name, LongName: longName},
			func(stream *avcodec.Parameters, options *avutil.Options) (picture.Reader, error) {
				return openDecoder(stream, hasSlices)
			})
	}
}

// decoder makes pictures from HuffYUV packets.
type decoder struct {
	picture.Base
	header
	tables
	hasSlices bool
	words     []byte // The data of a slice in the correct order.
	// diffs has the differences for one row of each component. All pixels of an RGB row are in the first one.
	diffs [3][]byte
}

// openDecoder makes a decoder.
//
// Parameters:
//   - stream: the properties of the stream.
//   - hasSlices: true if a packet can have more than one slice.
func openDecoder(stream *avcodec.Parameters, hasSlices bool) (picture.Reader, error) {
	d := &decoder{Base: picture.NewBase(stream), hasSlices: hasSlices}
	if stream.Width <= 0 || stream.Height <= 0 {
		return nil, picture.Invalid("size of the picture")
	}
	if err := d.readHeader(stream); err != nil {
		return nil, err
	}
	d.Stream.PixelFormat = d.format
	is422 := d.format == avutil.PixelFormatYUV422P
	if stream.Width%2 != 0 && (is422 || d.format == avutil.PixelFormatYUV420P) {
		return nil, picture.Invalid("odd width")
	}
	if d.predictor == predictMedian && (is422 && stream.Width%4 != 0 || d.version <= 2 && stream.Width < 4) {
		return nil, picture.Invalid("width for the median prediction")
	}
	if d.version >= 2 {
		if _, err := d.tables.read(&d.header, stream.Extradata[headerSize:]); err != nil {
			return nil, err
		}
	} else if err := d.setClassic(&d.header); err != nil {
		return nil, err
	}
	for i := range d.diffs {
		d.diffs[i] = make([]byte, 4*stream.Width)
	}
	return d, nil
}

// ReadPicture implements [picture.Reader].
func (d *decoder) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	data := packet.Data
	width, height := d.Stream.Width, d.Stream.Height
	if len(data) < (width*height+7)/8 {
		return nil, picture.Invalid("size of a frame")
	}
	d.words = losslessvideo.SwapWords(d.words, data)
	tableSize := 0
	if d.hasTables {
		var err error
		if tableSize, err = d.tables.read(&d.header, d.words); err != nil {
			return nil, err
		}
	}
	slices, sliceHeight, err := d.findSlices(data)
	if err != nil {
		return nil, err
	}
	f, err := d.NewFrame()
	if err != nil {
		return nil, err
	}
	for i, s := range slices {
		s.height = sliceHeight
		if len(slices) > 1 {
			s.top = height - (i+1)*sliceHeight
			d.words = losslessvideo.SwapWords(d.words, s.data)
		}
		if err = picture.Invalid("size of a slice"); len(d.words) >= tableSize {
			err = d.decodeSlice(f, bitio.NewReader(d.words[tableSize:]), s)
		}
		if err != nil {
			f.Release()
			return nil, err
		}
	}
	return f, nil
}

// slice is a part of a picture.
type slice struct {
	data   []byte
	top    int // The number of the first row.
	height int
}

// findSlices finds the data of the slices and their height. The bottom slice is the first one.
//
// Parameters:
//   - data: the data of a packet.
func (d *decoder) findSlices(data []byte) (slices []slice, height int, err error) {
	const (
		trailerSize = 16 // The position of the entries, the height of a slice, the number of slices and a zero, in reverse order.
		entrySize   = 8
	)
	trailer := len(data) - trailerSize
	if !d.hasSlices || len(data) <= 2*trailerSize || binary.LittleEndian.Uint32(data[trailer:]) != 0 {
		return []slice{{data: data}}, d.Stream.Height, nil
	}
	count := int(int32(binary.LittleEndian.Uint32(data[trailer+4:])))
	height = int(int32(binary.LittleEndian.Uint32(data[trailer+8:])))
	position := int(binary.LittleEndian.Uint32(data[trailer+12:]))
	if count < 0 || count*entrySize+position > trailer || d.shiftY != 0 || height <= 0 || count*height > d.Stream.Height {
		return nil, 0, picture.Invalid("slices")
	}
	if count == 1 {
		return []slice{{data: data}}, height, nil
	}
	for entries := data[position:][:count*entrySize]; len(entries) > 0; entries = entries[entrySize:] {
		start, size := int(binary.LittleEndian.Uint32(entries)), int(binary.LittleEndian.Uint32(entries[4:]))
		if size == 0 || start%4 != 0 || start+size > len(data) {
			return nil, 0, picture.Invalid("position of a slice")
		}
		slices = append(slices, slice{data: data[start:][:size]})
	}
	return slices, height, nil
}

// decodeSlice decodes a slice.
//
// Parameters:
//   - f: the frame.
//   - r: the bitstream.
//   - s: the position of the slice.
func (d *decoder) decodeSlice(f *avutil.Frame, r bitio.Reader, s slice) error {
	switch {
	case d.version > 2:
		for plane := range d.planes() {
			if d.depth == 8 {
				decodePlane(d, &r, f, plane, s.height, d.bytes[plane])
			} else {
				decodePlane(d, &r, f, plane, s.height, d.numbers[plane])
			}
		}
		return nil
	case d.bitsPerPixel >= 24:
		return d.decodeRGB(&r, f, s)
	}
	return d.decodeYUV(&r, f, s)
}
