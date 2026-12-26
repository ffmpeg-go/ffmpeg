// Quicktime Animation (RLE) Video Decoder
// Copyright (C) 2004 The FFmpeg project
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

// Ported to Go from libavcodec/qtrle.c in FFmpeg 9.1.

package quicktime

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// depth has the properties of the pixels with one number of bits. All instructions use groups of pixels.
type depth struct {
	format avutil.PixelFormat
	bits   int // The number of bits in the index of a color. It is zero if the packets have complete bytes.
	coded  int // The size of a group in the packet.
	size   int // The size of a group in the frame.
	// FFmpeg reads two groups, and then a last group, in these parts. If a part is not complete, all its bytes are zero.
	pair, one []int
}

// depths has the pixels that QuickTime Animation supports.
var depths = map[int]depth{
	1:  {avutil.PixelFormatPAL8, 1, 2, 16, nil, nil},
	2:  {avutil.PixelFormatPAL8, 2, 4, 16, nil, nil},
	4:  {avutil.PixelFormatPAL8, 4, 4, 8, nil, nil},
	8:  {avutil.PixelFormatPAL8, 0, 4, 4, nil, nil},
	16: {avutil.PixelFormatRGB555LE, 0, 2, 2, []int{2, 2}, []int{2}},
	24: {avutil.PixelFormatRGB24, 0, 3, 3, []int{4, 2}, []int{2, 1}},
	32: {avutil.PixelFormatARGB, 0, 4, 4, []int{8}, []int{4}},
}

// animation decodes QuickTime Animation, which has runs of equal pixels, and keeps the pixels that do not change.
type animation struct {
	picture.Kept
	depth
	palette [256]uint32
}

// openAnimation makes the decoder of a stream.
//
// Parameters:
//   - stream: the format of the stream.
func openAnimation(stream *avcodec.Parameters, _ *avutil.Options) (picture.Reader, error) {
	const gray = 32 // QuickTime adds this number if the colors are gray.
	bits := stream.BitsPerCodedSample
	properties, found := depths[bits]
	if !found && bits > gray {
		properties = depths[bits-gray]
		found = properties.format == avutil.PixelFormatPAL8
	}
	if !found {
		return nil, picture.Invalid("number of bits")
	}
	a := &animation{Kept: picture.NewKept(stream), depth: properties}
	a.Stream.PixelFormat = a.format
	return a, nil
}

// ReadPicture implements [picture.Reader].
func (a *animation) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	first, count, changes, err := a.readHeader(packet.Data)
	if err != nil {
		return nil, err
	}
	if !changes {
		if a.IsEmpty() {
			return nil, picture.Invalid("first picture")
		}
		return a.Show()
	}
	f, err := a.Previous()
	if err != nil {
		return nil, err
	}
	r := bitio.NewBytes(packet.Data)
	r.Skip(6)
	if first >= 0 {
		r.Skip(8)
	}
	first = max(first, 0)
	if a.bits == 1 {
		a.readOneBit(f, first, count, &r)
	} else {
		a.readRows(f, first, count, &r)
	}
	if a.format == avutil.PixelFormatPAL8 {
		picture.UpdatePalette(&a.palette, packet)
		copy(picture.Palette(f), a.palette[:])
	}
	return a.Show()
}

// readHeader finds the rows that a packet changes.
//
// Parameters:
//   - data: the packet.
//
// The result first is negative if the packet has no position, and thus changes the complete picture. If the result changes is
// false, the picture is the same as the previous picture.
func (a *animation) readHeader(data []byte) (first, count int, changes bool, err error) {
	const mostMissing = 95 // The usual value of the option discard_damaged_percentage.
	if len(data) < 8 {
		return 0, 0, false, nil
	}
	r := bitio.NewBytes(data)
	size := int(r.Big32() & 0x3FFFFFFF)
	if size-len(data) > size*mostMissing/100 {
		return 0, 0, false, picture.Invalid("size of the packet")
	}
	height := a.Stream.Height
	if r.Big16()&8 == 0 {
		return -1, height, true, nil
	}
	if len(data) < 14 {
		return 0, 0, false, nil
	}
	first = int(r.Big16())
	r.Skip(2)
	count = int(r.Big16())
	return first, count, count <= height-first, nil
}

// readRows changes the rows of a picture. If the data is not correct, the picture has the changes before the error.
//
// Parameters:
//   - f: the previous picture.
//   - first, count: the rows.
//   - r: the data.
func (a *animation) readRows(f *avutil.Frame, first, count int, r *bitio.Bytes) {
	const (
		endOfRow = -1
		move     = 0
	)
	stride := f.Linesize[0]
	pixels := f.Data[0][:stride*f.Height]
	for y := first; y < first+count; y++ {
		at := y*stride + (int(r.Byte())-1)*a.size
		for {
			if at < 0 || at > len(pixels) {
				return
			}
			code := int(int8(r.Byte()))
			if code == endOfRow {
				break
			}
			if r.Left() < 1 {
				return
			}
			if code == move {
				at += (int(r.Byte()) - 1) * a.size
				continue
			}
			if at = a.readRun(pixels, at, code, r); at < 0 {
				return
			}
		}
	}
}

// readOneBit is [animation.readRows] for pixels with one bit. In this format, each instruction starts with a movement, which
// can also go to the next row.
func (a *animation) readOneBit(f *avutil.Frame, first, count int, r *bitio.Bytes) {
	const newRow = 0x80
	stride := f.Linesize[0]
	pixels := f.Data[0][:stride*f.Height]
	row := (first - 1) * stride // The first instruction starts a row.
	at := row
	for count++; count > 0; {
		skip, code := int(r.Byte()), int(int8(r.Byte()))
		if code == 0 {
			return
		}
		if skip&newRow != 0 {
			count--
			row += stride
			at = row
		}
		at += (skip &^ newRow) * a.size
		if at < 0 || at > len(pixels) {
			return
		}
		if code == -1 {
			continue
		}
		if at = a.readRun(pixels, at, code, r); at < 0 {
			return
		}
	}
}

// readRun reads the pixels of one instruction. The result is the position after the last pixel. It is negative if the pixels
// do not fit in the picture.
//
// Parameters:
//   - pixels: the picture.
//   - at: the position of the first pixel.
//   - code: the number of groups. If it is negative, the packet has only one group, which the function repeats.
//   - r: the data.
func (a *animation) readRun(pixels []byte, at, code int, r *bitio.Bytes) int {
	end := at + max(code, -code)*a.size
	if code > 0 {
		if end > len(pixels) {
			return -1
		}
		a.readGroups(pixels[at:end], r)
		return end
	}
	var group [16]byte
	a.readGroups(group[:a.size], r)
	if end > len(pixels) {
		return -1
	}
	picture.Repeat(pixels[at:end], group[:a.size])
	return end
}

// readGroups reads the pixels of some groups. Pixels that are not in the packet become zero, but pixels with eight bits do not
// change.
//
// Parameters:
//   - dst: the pixels.
//   - r: the data.
func (a *animation) readGroups(dst []byte, r *bitio.Bytes) {
	if a.bits != 0 {
		src := r.Next(len(dst) / a.size * a.coded)
		n := len(src) * 8 / a.bits
		picture.Unpack(dst[:n], src, a.bits)
		clear(dst[n:])
		return
	}
	if a.format == avutil.PixelFormatPAL8 || r.Left() >= len(dst) {
		r.Read(dst)
	} else {
		a.readEnd(dst, r)
	}
	if a.format == avutil.PixelFormatRGB555LE {
		for i := 0; i+1 < len(dst); i += 2 {
			dst[i], dst[i+1] = dst[i+1], dst[i]
		}
	}
}

// readEnd is [animation.readGroups] at the end of a packet that does not have all groups.
func (a *animation) readEnd(dst []byte, r *bitio.Bytes) {
	for len(dst) > 0 {
		parts := a.pair
		if len(dst) < 2*a.size {
			parts = a.one
		}
		for _, size := range parts {
			if r.Read(dst[:size]) < size {
				clear(dst[:size])
			}
			dst = dst[size:]
		}
	}
}
