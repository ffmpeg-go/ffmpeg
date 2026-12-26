// The boxes around a JPEG 2000 codestream
// Copyright (c) 2007 Kamil Nowosad
// Copyright (c) 2013 Nicolas Bertrand <nicoinattendu@gmail.com>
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

// Ported to Go from libavcodec/jpeg2000dec.c in FFmpeg 9.1.

package jpeg2000

import (
	"bytes"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// signature is the first box of a JP2 file.
const signature = "\x00\x00\x00\x0CjP  \r\n\x87\n"

// findCodestream goes to the start of the codestream. If there are boxes before it, the function reads them.
func (d *decoder) findCodestream() error {
	if bytes.HasPrefix(d.data.Rest(), []byte(signature)) {
		d.data.Skip(len(signature))
		if !d.readBoxes() {
			return picture.Invalid("boxes before the codestream")
		}
	}
	start := bytes.Index(d.data.Rest(), []byte{markerCodestream >> 8, markerCodestream & 0xFF})
	if start < 0 {
		return picture.Invalid("start of the codestream")
	}
	d.data.Skip(start + 2)
	return nil
}

// readBoxes reads the boxes before the codestream. The result is false if there is no codestream.
func (d *decoder) readBoxes() bool {
	const most, headerSize = 10, 8 // The function examines only a small number of unknown boxes.
	for unknown := 0; unknown < most && d.data.Left() >= headerSize; {
		start := d.data.Position()
		size, name := int(d.data.Big32()), string(d.data.Next(4))
		least := headerSize
		if size == 1 {
			if d.data.Big32() != 0 {
				return false
			}
			size, least = int(d.data.Big32()), 2*headerSize
		}
		if size < least || start+size > math.MaxInt32 {
			return true // FFmpeg then examines the data after this position.
		}
		if name == "jp2c" {
			return true
		}
		if d.data.Left() < size {
			return false
		}
		if end := start + size; name == "jp2h" && size >= 2*headerSize {
			if d.readHeaderBoxes(end) {
				return true
			}
			d.data.Seek(end)
		} else {
			unknown++
			d.data.Seek(end)
		}
	}
	return false
}

// readHeaderBoxes reads the boxes with the properties of the picture.
//
// Parameters:
//   - end: the position of the end of the last box.
//
// The result is true if one of the boxes is the codestream.
func (d *decoder) readHeaderBoxes(end int) bool {
	const headerSize = 8
	for d.data.Left() >= headerSize {
		start := d.data.Position()
		size, name := int(d.data.Big32()), string(d.data.Next(4))
		if size < headerSize || start+size > end {
			return false
		}
		size -= headerSize
		switch {
		case name == "jp2c":
			return true
		case name == "colr" && size >= 7:
			method := d.data.Byte()
			if d.data.Skip(2); method == 1 {
				d.colorSpace = d.data.Big32()
			}
		case name == "pclr" && size >= 6:
			d.readPalette(size)
		case name == "cdef" && size >= 2:
			for range d.data.Big16() {
				channel, _, color := d.data.Big16(), d.data.Big16(), d.data.Big16()
				if channel < mostComponents && color < mostComponents {
					d.channels[channel] = int(color)
				}
			}
		case name == "res " && size >= 18:
			d.readResolution()
		}
		d.data.Seek(start + headerSize + size)
		if end-d.data.Position() < headerSize {
			break
		}
	}
	return false
}

// readPalette reads the box with the palette.
//
// Parameters:
//   - size: the size of the box without its header.
func (d *decoder) readPalette(size int) {
	const mostDepth = 16
	count, colors := int(d.data.Big16()), d.data.Byte()
	depths, entrySize := [3]int{}, 0
	for i := range depths {
		depths[i] = int(d.data.Byte()&0x7F) + 1
		entrySize += (depths[i] + 7) / 8
		if depths[i] > mostDepth {
			return
		}
	}
	if count > len(d.palette) || colors != 3 || size < entrySize*count {
		return
	}
	d.hasPalette = true
	for i := range count {
		color := uint32(0xFF)
		for _, depth := range depths {
			v := uint32(0)
			if depth <= 8 {
				v = uint32(d.data.Byte()) << (8 - depth)
				v |= v >> depth
			} else {
				v = uint32(d.data.Big16()) >> (depth - 8)
			}
			color = color<<8 | v
		}
		d.palette[i] = color
	}
}

// readResolution reads the box with the resolution, which gives the aspect ratio of the pixels.
func (d *decoder) readResolution() {
	d.data.Skip(4)
	if name := string(d.data.Next(4)); name != "resc" && name != "resd" {
		return
	}
	next := func() int64 { return int64(d.data.Big16()) }
	rowsNum, rowsDen, columnsNum, columnsDen := next(), next(), next(), next()
	rowsExponent, columnsExponent := int(d.data.Byte()), int(d.data.Byte())
	if rowsNum == 0 || rowsDen == 0 || columnsNum == 0 || columnsDen == 0 {
		return
	}
	common := min(rowsExponent, columnsExponent)
	columnsScale, rowsScale := math.Pow10(columnsExponent-common), math.Pow10(rowsExponent-common)
	columns, rows := columnsNum*rowsDen, rowsNum*columnsDen
	if float64(math.MaxInt64/columns) > columnsScale && float64(math.MaxInt64/rows) > rowsScale {
		aspect, _ := avutil.Reduce(int64(float64(columns)*columnsScale), int64(float64(rows)*rowsScale), math.MaxInt32)
		d.aspect = avutil.Rational{Num: aspect.Den, Den: aspect.Num}
	}
}

// newCodestream returns a codestream before the first marker.
//
// Parameters:
//   - data: the packet.
func newCodestream(data []byte) codestream {
	return codestream{size: len(data), data: bitio.NewBytes(data), current: -1, channels: [mostComponents]int{-1, -1, -1, -1}}
}
