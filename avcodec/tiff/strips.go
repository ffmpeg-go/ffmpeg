// This file decompresses the strips of TIFF files. A strip is a group of rows.
// Copyright (c) 2006 Konstantin Shishkov
// case TIFF_COPYRIGHT:
// ADD_METADATA(count, "copyright", NULL);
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

// Ported to Go from libavcodec/tiff.c in FFmpeg 9.1.

package tiff

import (
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/fax"
	"github.com/avsuite-go/ffmpeg/internal/lzw"
)

// target is the destination for the pixels of a file: a plane of the frame, or a memory that the decoder converts later.
type target struct {
	frame  *avutil.Frame
	plane  int
	memory []byte // If it is not nil, it replaces the frame.
	size   int    // The number of bytes in a row of the file.
	stride int    // The number of bytes in a row of the memory.
}

// row returns the memory of one row.
//
// Parameters:
//   - y: the number of the row.
func (t *target) row(y int) []byte {
	if t.memory != nil {
		return t.memory[y*t.stride:][:t.stride]
	}
	return picture.Row(t.frame, t.plane, y)
}

// source decompresses the bytes of a strip in sequence.
type source interface {
	// readRow fills a row. It returns the number of bytes that are correct, also if there is an error.
	readRow(row []byte) (count int, err error)
}

// rawSource is a [source] for data without compression.
type rawSource struct{ data []byte }

// readRow implements [source].
func (s *rawSource) readRow(row []byte) (int, error) {
	if len(s.data) < len(row) {
		return 0, picture.Invalid("size of a strip")
	}
	copy(row, s.data)
	s.data = s.data[len(row):]
	return len(row), nil
}

// lzwSource is a [source] for LZW compression.
type lzwSource struct{ *lzw.Decoder }

// readRow implements [source].
func (s lzwSource) readRow(row []byte) (int, error) {
	n := s.Read(row)
	if n < len(row) {
		return n, picture.Invalid("LZW data")
	}
	return n, nil
}

// packBitsSource is a [source] for data with repeated bytes and groups of different bytes.
type packBitsSource struct {
	bitio.Bytes
	isReversed bool // The first bit of a byte is the lowest one. The source does not change the pixels.
}

// readRow implements [source].
func (s *packBitsSource) readRow(row []byte) (n int, err error) {
	for n < len(row) {
		if s.Left() < 2 {
			return n, picture.Invalid("size of a strip")
		}
		code := s.Byte()
		if s.isReversed {
			code = bits.Reverse8(code)
		}
		count := int(int8(code)) + 1
		switch {
		case count > 0:
			if n+count > len(row) || s.Left() < count {
				return n, picture.Invalid("number of bytes")
			}
			copy(row[n:], s.Next(count))
		case code == 0x80: // This code has no meaning.
			continue
		default:
			count = 2 - count
			if n+count > len(row) {
				return n, picture.Invalid("number of repeated bytes")
			}
			picture.Repeat(row[n:n+count], []byte{s.Byte()})
		}
		n += count
	}
	return n, nil
}

// reverse inverts the sequence of the bits in each byte.
//
// Parameters:
//   - dst, src: the bytes. They can be the same memory.
func reverse(dst, src []byte) {
	for i, v := range src {
		dst[i] = bits.Reverse8(v)
	}
}

// readStrip decodes the rows of a strip.
//
// Parameters:
//   - t: the destination.
//   - data: the strip.
//   - first, count: the number of the first row, and the number of rows.
func (r *reader) readStrip(t *target, data []byte, first, count int) error {
	d := &r.tags
	if len(data) == 0 {
		return picture.Invalid("size of a strip")
	}
	isWhole := d.compression != compressionNone && d.compression != compressionPackBits // The source inverts the bits.
	if d.isReversed && isWhole {
		r.reversed = append(r.reversed[:0], data...)
		reverse(r.reversed, data)
		data = r.reversed
	}
	var s source
	switch d.compression {
	case compressionDeflate, compressionAdobeDeflate: // FFmpeg shows an empty picture for pixels with 12 bits.
		rows := count
		if r.isYUV {
			rows = (count + d.subsampling[1] - 1) / d.subsampling[1]
		}
		r.inflated = resize(r.inflated, t.size*count)
		written, err := r.inflate.Whole(r.inflated, data)
		if err != nil {
			return err
		}
		if written < t.size*rows {
			return picture.Invalid("size of a strip")
		}
		s = &rawSource{r.inflated}
	case compressionLZW:
		if err := r.lzw.Reset(8, data, true); err != nil {
			return err
		}
		s = lzwSource{&r.lzw}
	case compressionFax, compressionGroup3, compressionGroup4:
		if r.isYUV || r.isGray12 {
			return picture.Invalid("type of compression for these colors")
		}
		return r.readFax(t, data, first, count)
	default:
		if d.isSensor {
			if d.compression == compressionJPEG {
				if d.strips > 1 || !d.isBayer {
					return picture.Unsupported("strips with JPEG pictures")
				}
				return r.readJPEG(t.frame, data, 0, 0, d.width, d.height)
			}
			if r.isYUV || r.isGray12 {
				return picture.Invalid("colors in a DNG file")
			}
		}
		if d.compression == compressionNone {
			return r.readRaw(t, data, first, count)
		}
		if d.compression != compressionPackBits {
			return nil // As in FFmpeg, the picture stays black.
		}
		s = &packBitsSource{Bytes: bitio.NewBytes(data), isReversed: d.isReversed}
	}
	return r.readRows(t, s, first, count, d.isReversed && !isWhole)
}

// readRows decodes the rows of a strip with a [source].
//
// Parameters:
//   - t, first, count: refer to [reader.readStrip].
//   - s: the source.
//   - isReversed: true if the function must invert the sequence of the bits in each byte.
func (r *reader) readRows(t *target, s source, first, count int, isReversed bool) error {
	isDirect := !r.isYUV && !r.isGray12 && !r.isPacked
	step := 1
	if r.isYUV {
		step = r.tags.subsampling[1]
	}
	if !isDirect {
		r.line = resize(r.line, t.size)
	}
	for y := first; y < first+count; y += step {
		if isDirect {
			row := t.row(y)[:t.size]
			if _, err := s.readRow(row); err != nil {
				return err
			}
			if isReversed {
				reverse(row, row)
			}
			continue
		}
		if n, err := s.readRow(r.line); err != nil {
			if r.isPacked && r.tags.compression == compressionLZW { // As in FFmpeg, a row that is not complete is not correct.
				copy(t.row(y), r.line[:n])
			}
			return err
		}
		if r.isPacked {
			r.unpack(t.row(y), r.line, isReversed)
			continue
		}
		if isReversed {
			reverse(r.line, r.line)
		}
		if r.isYUV {
			r.unpackYUV(t.frame, r.line, y)
		} else {
			unpackGray(avutil.View[uint16](t.row(y))[:r.tags.width], r.line, 12, 0)
		}
	}
	return nil
}

// unpack gives each index into the palette its own byte.
//
// Parameters:
//   - dst: the row of the picture.
//   - src: the indexes.
//   - isReversed: true if the first index is in the lowest bits of a byte.
func (r *reader) unpack(dst, src []byte, isReversed bool) {
	picture.Unpack(dst[:r.tags.width], src, int(r.tags.bits))
	if isReversed { // As in FFmpeg, this occurs too late, and only for a part of the row.
		row := dst[:min(len(src), r.tags.width)]
		reverse(row, row)
	}
}

// unpackGray reads pixels that do not start at a byte.
//
// Parameters:
//   - dst: the row of the picture.
//   - src: the pixels.
//   - size: the number of bits in a pixel.
//   - shift: the number of zeros to add after these bits.
func unpackGray(dst []uint16, src []byte, size, shift int) {
	b := bitio.NewReader(src)
	for x := range dst {
		dst[x] = uint16(b.Bits(size) << shift)
	}
}

// unpackYUV divides the values of some rows between the planes.
//
// Parameters:
//   - f: the frame.
//   - src: the values. The luma values of each group come before its two chroma values.
//   - y: the number of the first row.
func (r *reader) unpackYUV(f *avutil.Frame, src []byte, y int) {
	d := &r.tags
	columns, rows := d.subsampling[0], d.subsampling[1]
	u, v := picture.Row(f, 1, y/rows), picture.Row(f, 2, y/rows)
	size := columns * rows
	var memory [4][]byte
	luma := memory[:rows]
	for i := range luma {
		luma[i] = picture.Row(f, 0, min(y+i, d.height-1))[:d.width]
	}
	for i := range (d.width-1)/columns + 1 {
		group := src[i*(size+2):][:size+2]
		for j, row := range luma {
			copy(row[i*columns:], group[j*columns:][:columns])
		}
		if end := (i + 1) * columns; end > d.width { // The last pixel gets the last value.
			for j, row := range luma {
				row[d.width-1] = group[j*columns+columns-1]
			}
		}
		u[i], v[i] = group[size], group[size+1]
	}
}

// readRaw decodes the rows of a strip without compression.
//
// Parameters: refer to [reader.readStrip].
func (r *reader) readRaw(t *target, data []byte, first, count int) error {
	d := &r.tags
	if !d.isSensor && (!d.isBayer || d.bits == 8 || d.bits == 16) && !(r.isPacked && d.isReversed) {
		return r.readRows(t, &rawSource{data}, first, count, d.isReversed)
	}
	for y := first; y < first+count; y++ {
		if len(data) < t.size {
			return picture.Invalid("size of a strip")
		}
		src, dst := data[:t.size], t.row(y)
		data = data[t.size:]
		switch {
		case d.isReversed:
			reverse(dst, src) // As in FFmpeg, the decoder does not unpack the pixels.
		case d.isBayer && d.bits&7 != 0:
			shift := 0
			if !d.isSensor {
				shift = int(16 - d.bits)
			}
			unpackGray(avutil.View[uint16](dst)[:d.width], src, int(d.bits), shift)
		case r.isPacked:
			r.unpack(dst, src, false)
		default:
			copy(dst, src)
		}
		if !d.isSensor {
			continue
		}
		if d.bits/d.count > 8 {
			row := avutil.View[uint16](dst)[:t.size/2*16/int(d.bits)*int(d.count)]
			d.sensor.row(row, row, y&1)
		} else {
			row := dst[:t.size*8/int(d.bits)*int(d.count)]
			d.sensor.smallRow(row, row, y&1)
		}
	}
	return nil
}

// readFax decodes a strip with one of the compressions for facsimile machines.
//
// Parameters: refer to [reader.readStrip].
func (r *reader) readFax(t *target, data []byte, first, count int) error {
	d := &r.tags
	format := fax.Modified
	switch {
	case d.compression == compressionGroup4:
		format = fax.Group4
	case d.compression == compressionGroup3 && d.faxOptions&1 != 0:
		format = fax.Group3Changes
	case d.compression == compressionGroup3:
		format = fax.Group3
	}
	r.inflated = resize(r.inflated, t.size*count)
	clear(r.inflated)
	err := fax.Decode(r.inflated, t.size, d.width, count, data, format)
	for i := range count {
		if src := r.inflated[i*t.size:][:t.size]; r.isPacked {
			r.unpack(t.row(first+i), src, false)
		} else {
			copy(t.row(first+i), src)
		}
	}
	return err
}
