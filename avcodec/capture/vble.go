// VBLE decoder
// Copyright (c) 2011 Derek Buitenhuis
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

// Ported to Go from libavcodec/vble.c in FFmpeg 9.1.

package capture

import (
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/losslessvideo"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// vble decodes the VBLE Lossless Codec. All pictures are independent.
type vble struct {
	picture.Base
	values []byte // The number of bits of each value, and then the value.
}

// openVBLE makes the decoder of a stream.
//
// Parameters:
//   - stream: the format of the stream.
func openVBLE(stream *avcodec.Parameters, _ *avutil.Options) (picture.Reader, error) {
	d := &vble{Base: picture.NewBase(stream)}
	d.Stream.PixelFormat = avutil.PixelFormatYUV420P
	size, err := avutil.ImageSize(d.Stream.PixelFormat, stream.Width, stream.Height)
	if err != nil {
		return nil, err
	}
	d.values = make([]byte, size)
	return d, nil
}

// ReadPicture implements [picture.Reader].
func (d *vble) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	const headerSize = 4 // The version, which has no effect.
	if len(packet.Data) < headerSize {
		return nil, picture.Invalid("size of the packet")
	}
	r := bitio.NewLittleReader(packet.Data[headerSize:])
	if err := d.readLengths(&r); err != nil {
		return nil, err
	}
	f, err := d.NewFrame()
	if err != nil {
		return nil, err
	}
	values := d.values
	for i := range f.Data {
		width, height := f.Width, f.Height
		if i > 0 {
			width, height = width/2, height/2
		}
		dst := newPlane(f, i, false)
		for y := range height {
			row := values[:width]
			values = values[width:]
			readVBLE(&r, row)
			if y == 0 {
				losslessvideo.AddLeft(dst.row(0)[:width], row, 0, allBits)
			} else if width > 0 {
				above := dst.row(y - 1)
				losslessvideo.AddMedian(dst.row(y)[:width], above, row, &losslessvideo.Neighbors[uint8]{Corner: above[0]}, allBits, allBits)
			}
		}
	}
	return f, nil
}

// readLengths reads the numbers of bits of all values. Each number has a code with the same number of zeros and then a one.
//
// Parameters:
//   - r: the bitstream.
func (d *vble) readLengths(r *bitio.LittleReader) error {
	const largest = 8
	all := 0
	for i := range d.values {
		n := bits.TrailingZeros32(r.Peek(largest + 1))
		if n > largest {
			return picture.Invalid("number of bits")
		}
		r.Skip(n + 1)
		d.values[i] = byte(n)
		all += n
	}
	if r.Left() < all {
		return picture.Invalid("size of the packet")
	}
	return nil
}

// readVBLE replaces the numbers of bits of a row with the values.
//
// Parameters:
//   - r: the bitstream.
//   - row: the row.
func readVBLE(r *bitio.LittleReader, row []byte) {
	for x, n := range row {
		if n > 0 {
			v := uint32(1)<<n + r.Bits(int(n)) - 1
			row[x] = byte(bitio.Unzigzag(v))
		}
	}
}
