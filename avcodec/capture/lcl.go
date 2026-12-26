// LCL (LossLess Codec Library) MSZH and ZLIB decoders
// Copyright (c) 2002-2004 Roberto Togni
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

// Ported to Go from libavcodec/lcldec.c in FFmpeg 9.1.

package capture

import (
	"encoding/binary"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/inflate"
)

// lclLayout tells how the bytes of a pixel format are in a packet. A group has the luma values of some rows, then the values of
// the first chroma plane, and then those of the second one.
type lclLayout struct {
	format  avutil.PixelFormat
	columns int // The number of luma values in one row of a group, or zero for the color model RGB.
	rows    int
	chroma  int  // The number of values in a group for each chroma plane.
	partial bool // The width can have an incomplete group, which is not in the packet.
}

// size returns the number of bytes in a group.
func (l *lclLayout) size() int { return l.columns*l.rows + 2*l.chroma }

// lclLayouts are the layouts for the numbers in the header of the stream.
var lclLayouts = []lclLayout{
	{avutil.PixelFormatYUV444P, 1, 1, 1, false},
	{avutil.PixelFormatYUV422P, 4, 1, 2, true},
	{format: avutil.PixelFormatBGR24},
	{avutil.PixelFormatYUV411P, 4, 1, 1, true},
	{avutil.PixelFormatYUV422P, 2, 1, 1, false},
	{avutil.PixelFormatYUV420P, 2, 2, 1, false},
}

// lcl decodes the two codecs of the LossLess Codec Library. All pictures are independent.
type lcl struct {
	picture.Base
	layout      lclLayout
	hasZlib     bool
	isSplit     bool // Two threads compressed the picture.
	hasFilter   bool // The values are the differences to the values on their left.
	compression int8
	size        int    // The size of the picture without compression.
	buffer      []byte // The picture without compression, and some more bytes.
	stream      inflate.Decoder
}

// These are the special values of lcl.compression.
const (
	mszhCompressed   = 0
	mszhUncompressed = 1
	zlibNormal       = -1
	zlibLargest      = 9
)

// openLCL makes the decoder of a stream.
//
// Parameters:
//   - stream: the format of the stream.
func openLCL(stream *avcodec.Parameters, _ *avutil.Options) (picture.Reader, error) {
	const (
		headerSize = 8
		split      = 1
		filter     = 4
		alignment  = 4
	)
	header := stream.Extradata
	if len(header) < headerSize {
		return nil, picture.Invalid("size of the header")
	}
	if int(header[4]) >= len(lclLayouts) {
		return nil, picture.Invalid("pixel format")
	}
	d := &lcl{Base: picture.NewBase(stream), layout: lclLayouts[header[4]], hasZlib: stream.ID == "zlib", compression: int8(header[5])}
	l := &d.layout
	d.isSplit, d.hasFilter = header[6]&split != 0, header[6]&filter != 0 && d.hasZlib
	width, height := stream.Width, stream.Height
	d.Stream.PixelFormat = l.format
	if l.columns == 0 {
		d.size = d.alignedRow() * height
	} else {
		if width%l.columns != 0 && !l.partial || height%l.rows != 0 {
			return nil, picture.Unsupported("size of the picture")
		}
		d.size = width / l.columns * (height / l.rows) * l.size()
	}
	isValid := d.compression >= zlibNormal && d.compression <= zlibLargest
	if !d.hasZlib {
		isValid = d.compression == mszhCompressed || d.compression == mszhUncompressed
	}
	if !isValid {
		return nil, picture.Invalid("compression")
	}
	d.buffer = make([]byte, d.size+alignment) // A step of the method MSZH can write four bytes at the end.
	return d, nil
}

// alignedRow returns the number of bytes in a row of a picture with the color model RGB, with its padding.
func (d *lcl) alignedRow() int { return (d.Stream.Width*3 + 3) &^ 3 }

// ReadPicture implements [picture.Reader].
func (d *lcl) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	data, err := d.decompress(packet.Data)
	if err != nil {
		return nil, err
	}
	f, err := d.NewFrame()
	if err != nil {
		return nil, err
	}
	if d.layout.columns > 0 {
		if d.hasFilter {
			d.addLeft(data)
		}
		d.unpack(f, data)
		return f, nil
	}
	row, stride := 3*f.Width, d.alignedRow()
	if d.hasFilter {
		addLeftPixels(data, row, f.Height)
	}
	if len(data) < stride*f.Height {
		stride = row
	}
	dst := newPlane(f, 0, true)
	for y := range f.Height {
		copy(dst.row(y)[:row], data[y*stride:])
	}
	return f, nil
}

// decompress returns the values of a picture.
//
// Parameters:
//   - data: the packet.
func (d *lcl) decompress(data []byte) ([]byte, error) {
	const headerSize = 8 // The sizes of the two parts of a split packet.
	pixels := d.Stream.Width * d.Stream.Height
	isRGB := d.layout.columns == 0
	complete := d.buffer[:d.size]
	switch {
	case !d.hasZlib && d.compression == mszhUncompressed:
		smallest := d.size
		if isRGB {
			smallest = pixels * 3
		}
		if len(data) < smallest {
			return nil, picture.Invalid("size of the packet")
		}
		return data, nil
	case !d.hasZlib && (isRGB && len(data) == d.size || d.layout.format == avutil.PixelFormatYUV444P && len(data) == pixels*3):
		return data, nil
	case d.hasZlib && d.compression == zlibNormal && isRGB && len(data) == pixels*3:
		// The original library also writes such pictures without compression.
		if !d.hasFilter {
			return data, nil
		}
		return d.buffer[:copy(d.buffer, data)], nil

	case d.isSplit:
		if len(data) < headerSize {
			return nil, picture.Invalid("size of the packet")
		}
		first := int(binary.LittleEndian.Uint32(data))
		half := min(int(binary.LittleEndian.Uint32(data[4:])), d.size)
		data = data[headerSize:]
		if !d.hasZlib {
			if first > len(data) || d.unpackRuns(data, first, 0) != half || d.unpackRuns(data[first:], len(data)-first, half) != half {
				return nil, picture.Invalid("size of a part")
			}
			return complete, nil
		}
		first = min(first, len(data))
		if _, err := d.inflate(data[:first], 0, half); err != nil {
			return nil, err
		}
		n, err := d.inflate(data[first:], half, half)
		if err != nil {
			return nil, err
		}
		clear(complete[half+n:])
		return complete, nil

	case !d.hasZlib:
		const missing = 2 // Some pictures with a size that is not a multiple of four do not have the last bytes.
		n := d.unpackRuns(data, len(data), 0)
		if n != d.size && n != d.size-missing {
			return nil, picture.Invalid("size of the picture")
		}
		return d.buffer[:d.size], nil
	}
	if _, err := d.inflate(data, 0, d.size); err != nil {
		return nil, err
	}
	return complete, nil
}

// inflate decompresses a part of a picture with zlib. It returns the number of bytes.
//
// Parameters:
//   - src: the compressed data.
//   - start: the position of the part in the buffer.
//   - size: the correct number of bytes.
func (d *lcl) inflate(src []byte, start, size int) (int, error) {
	dst := d.buffer[start:d.size]
	n, err := d.stream.Whole(dst, src)
	if err != nil {
		return 0, err
	}
	if n > size {
		return 0, picture.Invalid("size of a part")
	}
	if n < size {
		clear(dst[n:])
	}
	return n, nil
}

// unpackRuns decompresses a part of a picture with the method MSZH. It returns the number of bytes, and the other bytes of the
// buffer become zero.
//
// Parameters:
//   - src: the compressed data and the bytes after it.
//   - size: the number of bytes of compressed data.
//   - start: the position of the part in the buffer.
func (d *lcl) unpackRuns(src []byte, size, start int) int {
	const (
		unit = 4 // A literal has this number of bytes, and a run has a multiple of it.
		many = 8 * unit
	)
	dst, end := d.buffer[start:], d.size-start
	r := bitio.NewBytes(src)
	at := 0
	copyLiterals := func(count int) {
		n := r.Read(dst[at:][:count])
		clear(dst[at+n : at+count])
		at += count
	}
	mask, bit := r.Byte(), byte(0x80)
	for r.Position() < size && at < end {
		if mask&bit == 0 {
			copyLiterals(unit)
		} else {
			v := int(r.Little16())
			count := min((v>>11+1)*unit, end-at)
			if back := min(v&0x7ff, at); back > 0 {
				copyBack(dst, at, back, count)
			} else {
				clear(dst[at:][:count])
			}
			at += count
		}
		if bit = bits.RotateLeft8(bit, -1); bit == 0x80 {
			for mask = r.Byte(); mask == 0 && end-at >= many && size-r.Position() >= many; mask = r.Byte() {
				copyLiterals(many)
			}
		}
	}
	if at < end {
		clear(dst[at:end])
	}
	return at
}

// copyBack repeats earlier bytes. The source and the destination can have bytes in common.
//
// Parameters:
//   - data: the bytes.
//   - at: the position of the destination.
//   - back: the distance to the source.
//   - count: the number of bytes.
func copyBack(data []byte, at, back, count int) {
	source := at - back
	for end := at + count; at < end; {
		at += copy(data[at:end], data[source:at])
	}
}

// addLeft adds the values on the left in a picture with the color model YUV. The first value of each row is the difference to zero.
//
// Parameters:
//   - data: the values.
func (d *lcl) addLeft(data []byte) {
	l := &d.layout
	size := l.size()
	luma := l.columns * l.rows
	if l.format == avutil.PixelFormatYUV444P {
		addLeftPixels(data, 3*d.Stream.Width, d.Stream.Height)
		return
	}
	each := d.Stream.Width / l.columns * size
	for ; len(data) >= each && each > 0; data = data[each:] {
		var left [4]byte // The luma values for the two rows, and the chroma values.
		for group := data[:each]; len(group) >= size; group = group[size:] {
			for i := range group[:size] {
				channel := i / l.columns
				if i >= luma {
					channel = 2 + (i-luma)/l.chroma
				}
				left[channel] -= group[i]
				group[i] = left[channel]
			}
		}
	}
}

// addLeftPixels adds the values on the left in a picture with three bytes for each pixel. The first pixel of each row has no
// prediction. The last two bytes of a pixel are one number.
//
// Parameters:
//   - data: the pixels, without space between the rows.
//   - size: the number of bytes in a row.
//   - height: the number of rows.
func addLeftPixels(data []byte, size, height int) {
	for y := range height {
		row := data[y*size:][:size]
		first, others := row[0], binary.LittleEndian.Uint16(row[1:])
		for row = row[3:]; len(row) >= 3; row = row[3:] {
			first -= row[0]
			others -= binary.LittleEndian.Uint16(row[1:])
			row[0] = first
			binary.LittleEndian.PutUint16(row[1:], others)
		}
	}
}

// unpack writes the values of a picture with the color model YUV to a frame. The first row in the data is the last one of the
// picture.
//
// Parameters:
//   - f: the frame.
//   - data: the values.
func (d *lcl) unpack(f *avutil.Frame, data []byte) {
	l := &d.layout
	size, luma := l.size(), l.columns*l.rows
	groups := f.Width / l.columns
	planes := [3]plane{newPlane(f, 0, true), newPlane(f, 1, true), newPlane(f, 2, true)}
	for y := range f.Height / l.rows {
		row := data[y*groups*size:][:groups*size]
		for i := range l.rows {
			dst := planes[0].row(y*l.rows + i)
			for x := range groups {
				copy(dst[x*l.columns:][:l.columns], row[x*size+i*l.columns:])
			}
		}
		for i := range 2 {
			dst := planes[1+i].row(y)
			start := luma + i*l.chroma
			for x := range groups {
				for j, v := range row[x*size+start:][:l.chroma] {
					dst[x*l.chroma+j] = v + gray
				}
			}
			if n := groups * l.chroma; n > 0 && f.Width%l.columns != 0 {
				dst[n] = dst[n-1] // The incomplete group is not in the packet.
			}
		}
	}
}
