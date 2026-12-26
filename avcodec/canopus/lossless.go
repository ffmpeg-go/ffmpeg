// Canopus Lossless Codec decoder
// Copyright (c) 2012-2013 Derek Buitenhuis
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

// Ported to Go from libavcodec/cllc.c in FFmpeg 9.1.

package canopus

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/losslessvideo"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// losslessDecoder decodes the Canopus Lossless Codec. All pictures are independent. The prediction of a value is the value to the
// left, and the prediction of the first value in a row is the one above it.
type losslessDecoder struct {
	reader
	words []byte
}

// openLossless makes the decoder of a stream.
//
// Parameters:
//   - stream: the format of the stream.
func openLossless(stream *avcodec.Parameters, _ *avutil.Options) (picture.Reader, error) {
	return &losslessDecoder{reader: reader{picture.NewBase(stream)}}, nil
}

// ReadPicture implements [picture.Reader].
func (d *losslessDecoder) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	data, err := d.readInfo(packet.Data)
	if err != nil {
		return nil, err
	}
	d.words = losslessvideo.SwapPairs(d.words, data[:len(data)&^1])
	r := bitio.NewReader(d.words)
	if r.Left() < d.Stream.Width*d.Stream.Height || len(data) < 2 {
		return nil, picture.Invalid("size of the packet")
	}
	var read func(f *avutil.Frame, r *bitio.Reader) error
	switch data[1] {
	case 0:
		d.Stream.PixelFormat, read = avutil.PixelFormatYUV422P, readYUV
	case 1, 2:
		d.Stream.PixelFormat, read = avutil.PixelFormatRGB24, readRGB
	case 3:
		d.Stream.PixelFormat, read = avutil.PixelFormatARGB, readARGB
	default:
		return nil, picture.Invalid("type of the picture")
	}
	f, err := d.NewFrame()
	if err != nil {
		return nil, err
	}
	if err := read(f, &r); err != nil {
		f.Release()
		return nil, err
	}
	return f, nil
}

// readTables reads the tables with the codes.
//
// Parameters:
//   - r: the bitstream.
//   - tables: gets the tables.
func readTables(r *bitio.Reader, tables []*bitio.VLC) (err error) {
	const longest = 14
	for i := range tables {
		counts := make([]int, r.Bits(5))
		if len(counts) > longest {
			return picture.Invalid("length of the codes")
		}
		var symbols []uint8
		for j := range counts {
			counts[j] = int(r.Bits(9))
			if len(symbols)+counts[j] > 256 {
				return picture.Invalid("number of codes")
			}
			for range counts[j] {
				symbols = append(symbols, uint8(r.Bits(8)))
			}
		}
		if tables[i], err = bitio.NewVLC(9, bitio.CodesFromCounts(counts, symbols)); err != nil {
			return picture.Invalid("table")
		}
	}
	return nil
}

// readRow reads one component of a row. It returns the first value.
//
// Parameters:
//   - r: the bitstream.
//   - codes: the codes of the component.
//   - dst: gets the values.
//   - step: the distance between two values.
//   - left: the prediction of the first value.
func readRow(r *bitio.Reader, codes *bitio.VLC, dst []byte, step int, left byte) byte {
	for i := 0; i < len(dst); i += step {
		left += byte(r.VLC(codes))
		dst[i] = left
	}
	return dst[0]
}

// readYUV reads a picture with three planes.
//
// Parameters:
//   - f: gets the picture.
//   - r: the bitstream.
func readYUV(f *avutil.Frame, r *bitio.Reader) error {
	r.Skip(8)
	if r.Bits(8) != 0 {
		return picture.Unsupported("blocks in a lossless picture")
	}
	var tables [2]*bitio.VLC
	if err := readTables(r, tables[:]); err != nil {
		return err
	}
	first := [3]byte{gray, gray, gray}
	codes := [3]*bitio.VLC{tables[0], tables[1], tables[1]}
	sizes := [3]int{f.Width, f.Width >> 1, f.Width >> 1}
	for y := range f.Height {
		for i := range first {
			if sizes[i] > 0 {
				first[i] = readRow(r, codes[i], picture.Row(f, i, y)[:sizes[i]], 1, first[i])
			}
		}
	}
	return nil
}

// readRGB reads a picture with packed pixels of three components. A row has all red values, then the green and the blue ones. The
// parameters are the same as for [readYUV].
func readRGB(f *avutil.Frame, r *bitio.Reader) error {
	r.Skip(16)
	var tables [3]*bitio.VLC
	if err := readTables(r, tables[:]); err != nil {
		return err
	}
	first := [len(tables)]byte{gray, gray, gray}
	for y := range f.Height {
		row := picture.Row(f, 0, y)[:len(tables)*f.Width]
		for i, codes := range tables {
			first[i] = readRow(r, codes, row[i:], len(tables), first[i])
		}
	}
	return nil
}

// readARGB reads a picture with alpha. A pixel has no color if its alpha is zero. The parameters are the same as for [readYUV].
func readARGB(f *avutil.Frame, r *bitio.Reader) error {
	r.Skip(16)
	var tables [4]*bitio.VLC
	if err := readTables(r, tables[:]); err != nil {
		return err
	}
	first := [len(tables)]byte{0, gray, gray, gray}
	for y := range f.Height {
		row := picture.Row(f, 0, y)[:len(tables)*f.Width]
		left := first
		for x := 0; x < len(row); x += len(tables) {
			pixel := (*[len(tables)]byte)(row[x:])
			left[0] += byte(r.VLC(tables[0]))
			if left[0] == 0 {
				*pixel = [len(tables)]byte{}
				continue
			}
			for i := 1; i < len(tables); i++ {
				left[i] += byte(r.VLC(tables[i]))
			}
			*pixel = left
		}
		if first[0] = row[0]; first[0] != 0 {
			first = [len(tables)]byte(row)
		}
	}
	return nil
}
