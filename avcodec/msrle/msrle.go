// Microsoft RLE decoder
// Copyright (c) 2003 The FFmpeg project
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

// Ported to Go from libavcodec/msrledec.c, libavcodec/msrle.c and libavcodec/aasc.c in FFmpeg 9.1.

// Package msrle decodes the run length formats of Microsoft and Autodesk. BMP files and other codecs also use them.
package msrle

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	picture.Register(avcodec.Descriptor{Name: "msrle", LongName: "Microsoft RLE"}, open(readMicrosoft, map[int]avutil.PixelFormat{
		1: avutil.PixelFormatMONOWHITE, 4: avutil.PixelFormatPAL8, 8: avutil.PixelFormatPAL8, 24: avutil.PixelFormatBGR24,
	}))
	picture.Register(avcodec.Descriptor{Name: "aasc", LongName: "Autodesk RLE"}, open(readAutodesk, map[int]avutil.PixelFormat{
		8: avutil.PixelFormatPAL8, 16: avutil.PixelFormatRGB555LE, 24: avutil.PixelFormatBGR24,
	}))
}

// These bytes come after a zero byte.
const (
	endOfRow     = 0
	endOfPicture = 1
	move         = 2 // All larger values are the number of pixels that are not compressed.
)

// Decode changes the pixels of a frame. The first row of the data is the last row of the frame. If the data is not correct,
// the frame has the pixels before the error.
//
// Parameters:
//   - f: the frame.
//   - bits: the number of bits in a pixel.
//   - r: the data.
func Decode(f *avutil.Frame, bits int, r *bitio.Bytes) error {
	switch bits {
	case 4:
		return decode4(f, r)
	case 8, 16, 24, 32:
		return decodeBytes(f, bits/8, r)
	}
	return picture.Unsupported("number of bits")
}

// decode4 is [Decode] for pixels with four bits. The frame has one byte for each pixel.
//
// Parameters:
//   - f, r: refer to Decode.
func decode4(f *avutil.Frame, r *bitio.Bytes) error {
	x := 0
	for y := f.Height - 1; y >= 0 && x <= f.Width; {
		if r.Left() <= 0 {
			return picture.Invalid("size of the picture")
		}
		row := picture.Row(f, 0, y)[:f.Width]
		if run := int(r.Byte()); run != 0 {
			if x+run > f.Width+1 {
				return picture.Invalid("size of a run")
			}
			colors := r.Byte()
			for i := range row[x:min(x+run, f.Width)] {
				row[x+i] = colors >> 4
				colors = colors<<4 | colors>>4
			}
			x = min(x+run, f.Width)
			continue
		}
		switch command := int(r.Byte()); command {
		case endOfRow:
			x, y = 0, y-1
		case endOfPicture:
			return nil
		case move:
			x += int(r.Byte())
			y -= int(r.Byte())
		default:
			size := (command + 1) / 2
			if x+command > f.Width || r.Left() < size {
				return picture.Invalid("number of pixels")
			}
			src := r.Next(size)
			for i := range row[x:][:command] {
				row[x+i] = src[i/2] >> (4 &^ (i << 2)) & 15
			}
			x += command
			r.Skip(size & 1) // The size is a multiple of two bytes.
		}
	}
	if r.Left() > 0 {
		return picture.Invalid("size of the packet")
	}
	return nil
}

// decodeBytes is [Decode] for pixels that have one or more bytes. A run that does not fit in the row changes nothing.
//
// Parameters:
//   - f, r: refer to Decode.
//   - size: the number of bytes in a pixel.
func decodeBytes(f *avutil.Frame, size int, r *bitio.Bytes) error {
	y := f.Height - 1
	row, x := picture.Row(f, 0, y), 0 // The horizontal position is in bytes.
	for r.Left() > 0 {
		if run := int(r.Byte()) * size; run != 0 {
			if x+run <= len(row) {
				fill(row[x:][:run], r, size)
				x += run
			}
			continue
		}
		switch command := int(r.Byte()); command {
		case endOfRow:
			if y--; y < 0 {
				if r.Big16() == endOfPicture {
					return nil
				}
				return picture.Invalid("number of rows")
			}
			row, x = picture.Row(f, 0, y), 0
		case endOfPicture:
			return nil
		case move:
			x += int(r.Byte()) * size
			y -= int(r.Byte())
			if y < 0 || x/size >= len(row)/size {
				return picture.Invalid("position")
			}
			row = picture.Row(f, 0, y)
		default:
			count := command * size
			if x+count > len(row) {
				r.Skip(2 * size)
				continue
			}
			if r.Left() < count {
				return picture.Invalid("number of pixels")
			}
			r.Read(row[x:][:count])
			x += count
			if size == 1 {
				r.Skip(command & 1) // The size is a multiple of two bytes.
			}
		}
	}
	return nil
}

// fill reads one pixel and repeats it.
//
// Parameters:
//   - dst: the destination, which is not empty.
//   - r: the data. If a part of the pixel is not there, it is zero.
//   - size: the number of bytes in a pixel.
func fill(dst []byte, r *bitio.Bytes, size int) {
	pixel := dst[:size]
	if n := r.Read(pixel); n < size {
		if size != 3 {
			n = 0 // The pixel is one number, which FFmpeg reads completely or not at all.
		}
		clear(pixel[n:])
	}
	picture.Repeat(dst, pixel)
}

// decoder contains the parts that the two codecs have in common.
type decoder struct {
	picture.Kept
	bits    int
	palette [256]uint32
	read    func(d *decoder, f *avutil.Frame, packet *avcodec.Packet) error
}

// open returns the function that makes a decoder.
//
// Parameters:
//   - read: changes the picture.
//   - formats: the pixel format for each number of bits in a pixel.
func open(read func(*decoder, *avutil.Frame, *avcodec.Packet) error, formats map[int]avutil.PixelFormat,
) func(*avcodec.Parameters, *avutil.Options) (picture.Reader, error) {
	return func(stream *avcodec.Parameters, _ *avutil.Options) (picture.Reader, error) {
		d := &decoder{Kept: picture.NewKept(stream), bits: stream.BitsPerCodedSample, read: read}
		format, found := formats[d.bits]
		if !found {
			return nil, picture.Invalid("number of bits")
		}
		d.Stream.PixelFormat = format
		for i := range min(len(stream.Extradata)/4, len(d.palette)) {
			d.palette[i] = picture.Opaque | binary.LittleEndian.Uint32(stream.Extradata[4*i:])
		}
		return d, nil
	}
}

// ReadPicture implements [picture.Reader].
func (d *decoder) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	f, err := d.Previous()
	if err != nil {
		return nil, err
	}
	if err := d.read(d, f, packet); err != nil {
		return nil, err
	}
	if f.PixelFormat == avutil.PixelFormatPAL8 {
		copy(picture.Palette(f), d.palette[:])
	}
	return d.Show()
}

// readMicrosoft changes a picture. If the packet has the size of a complete picture, it is not compressed.
//
// Parameters:
//   - d: the decoder.
//   - f: the previous picture.
//   - packet: the packet.
func readMicrosoft(d *decoder, f *avutil.Frame, packet *avcodec.Packet) error {
	if len(packet.Data) < 2 {
		return picture.Invalid("size of the packet")
	}
	picture.UpdatePalette(&d.palette, packet)
	stride := (f.Width*d.bits + 31) / 32 * 4
	if f.Height*stride != len(packet.Data) {
		r := bitio.NewBytes(packet.Data)
		_ = Decode(f, d.bits, &r) // As in FFmpeg, the user gets the part before an error.
		return nil
	}
	for y := range f.Height {
		row, src := picture.Row(f, 0, y), packet.Data[(f.Height-1-y)*stride:]
		if d.bits == 4 {
			picture.Unpack(row[:f.Width], src, d.bits)
		} else {
			copy(row, src[:(f.Width*d.bits+7)/8])
		}
	}
	return nil
}

// readAutodesk changes a picture.
//
// Parameters:
//   - d: the decoder.
//   - f: the previous picture.
//   - packet: the packet.
func readAutodesk(d *decoder, f *avutil.Frame, packet *avcodec.Packet) error {
	r := bitio.NewBytes(packet.Data)
	if r.Left() < 4 {
		return picture.Invalid("size of the packet")
	}
	switch d.Tag() {
	case "AAS4":
		_ = Decode(f, 8, &r)
		return nil
	case "AASC":
	default:
		return picture.Unsupported("tag of the codec")
	}
	switch r.Little32() {
	case 0:
		size := d.bits / 8
		stride := (f.Width*size + size) &^ size
		if r.Left() < stride*f.Height {
			return picture.Invalid("size of the packet")
		}
		for y := f.Height - 1; y >= 0; y-- {
			copy(picture.Row(f, 0, y)[:f.Width*size], r.Next(stride))
		}
	case 1:
		_ = Decode(f, 8, &r)
	default:
		return picture.Unsupported("compression")
	}
	return nil
}
