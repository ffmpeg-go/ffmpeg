// BitJazz SheerVideo decoder
// Copyright (c) 2016 Paul B Mahol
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

// Ported to Go from libavcodec/sheervideo.c in FFmpeg 9.1.

package capture

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/losslessvideo"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// sheerLengths has the number of codes for each length. The codes are in ascending order. Their lengths increase from 1 to 16,
// and then decrease to 1.
type sheerLengths struct {
	counts  [30]uint8 // The numbers for all lengths without 16.
	longest uint16    // The number of codes with 16 bits.
}

// These are the codes for each group of pixel formats. The first table is for the luma or red values.
var (
	sheerRGB = [2]sheerLengths{
		{[30]uint8{0, 0, 2, 2, 3, 3, 5, 5, 8, 8, 10, 9, 14, 15, 18, 17, 16, 13, 10, 10, 8, 7, 6, 5, 3, 2, 3, 0, 0, 0}, 54},
		{[30]uint8{0, 2, 0, 2, 0, 1, 1, 0, 2, 1, 3, 3, 4, 7, 13, 11, 8, 4, 3, 3, 1, 2, 1, 0, 1, 0, 1, 2, 0, 0}, 180},
	}
	sheerRGBI = [2]sheerLengths{
		{[30]uint8{0, 0, 1, 3, 3, 3, 6, 8, 8, 11, 12, 15, 18, 21, 38, 0, 22, 19, 15, 12, 11, 7, 8, 6, 4, 2, 3, 0, 0, 0}, 0},
		{[30]uint8{1, 0, 1, 1, 1, 1, 2, 1, 2, 4, 3, 5, 5, 6, 12, 14, 6, 6, 5, 3, 3, 3, 2, 1, 1, 2, 0, 1, 0, 0}, 164},
	}
	sheerYBR = [2]sheerLengths{
		{[30]uint8{0, 0, 2, 2, 2, 3, 5, 5, 7, 7, 8, 9, 13, 13, 19, 16, 14, 12, 9, 9, 7, 6, 6, 4, 4, 1, 2, 1, 0, 0}, 70},
		{[30]uint8{1, 1, 0, 1, 0, 1, 0, 0, 1, 1, 2, 2, 3, 5, 5, 5, 5, 3, 2, 2, 1, 0, 1, 0, 0, 1, 0, 1, 0, 0}, 212},
	}
	sheerYBYR = [2]sheerLengths{
		{[30]uint8{0, 0, 2, 2, 3, 3, 5, 5, 8, 8, 10, 10, 13, 15, 19, 18, 15, 12, 10, 10, 8, 7, 6, 5, 3, 2, 3, 0, 0, 0}, 54},
		{[30]uint8{1, 1, 0, 1, 0, 1, 0, 1, 1, 2, 2, 3, 2, 5, 5, 5, 4, 3, 2, 2, 2, 1, 1, 1, 1, 0, 0, 1, 0, 0}, 208},
	}
	sheerBYRY = [2]sheerLengths{
		{[30]uint8{0, 0, 2, 2, 2, 3, 5, 5, 7, 7, 8, 11, 10, 14, 19, 14, 16, 12, 10, 8, 7, 6, 6, 4, 4, 1, 2, 1, 0, 0}, 70},
		{[30]uint8{1, 1, 0, 1, 0, 1, 0, 1, 2, 1, 2, 2, 3, 4, 6, 6, 4, 2, 3, 2, 1, 1, 1, 1, 1, 0, 0, 1, 0, 0}, 208},
	}
	sheerYBR10I = [2]sheerLengths{
		{[30]uint8{0, 0, 1, 0, 3, 8, 9, 12, 19, 27, 27, 39, 50, 63, 93, 89, 64, 50, 38, 26, 26, 20, 12, 9, 8, 3, 0, 0, 0, 0}, 328},
		{[30]uint8{0, 1, 1, 2, 2, 1, 2, 2, 4, 4, 6, 7, 9, 13, 28, 28, 12, 11, 6, 7, 5, 3, 3, 1, 1, 2, 2, 1, 0, 0}, 860},
	}
	sheerYBR10 = [2]sheerLengths{
		{[30]uint8{0, 0, 0, 1, 6, 6, 8, 12, 18, 21, 27, 29, 36, 47, 71, 72, 46, 36, 29, 27, 21, 17, 13, 7, 7, 5, 0, 0, 0, 0}, 462},
		{[30]uint8{0, 1, 2, 1, 2, 1, 1, 1, 2, 3, 2, 5, 6, 10, 20, 20, 10, 6, 4, 3, 2, 2, 2, 1, 1, 1, 2, 1, 0, 0}, 912},
	}
	sheerRGBX = [2]sheerLengths{
		{[30]uint8{0, 0, 0, 1, 3, 9, 10, 13, 19, 26, 28, 35, 40, 53, 77, 77, 50, 42, 34, 28, 25, 19, 13, 10, 8, 4, 0, 0, 0, 0}, 400},
		{[30]uint8{0, 0, 1, 2, 6, 4, 3, 2, 3, 4, 6, 8, 10, 18, 39, 39, 18, 11, 8, 6, 4, 4, 1, 3, 5, 4, 3, 0, 0, 0}, 812},
	}
	sheerYRY10 = [2]sheerLengths{
		{[30]uint8{0, 0, 0, 1, 6, 6, 8, 12, 18, 21, 27, 29, 36, 47, 71, 72, 46, 36, 29, 27, 21, 17, 13, 7, 7, 5, 0, 0, 0, 0}, 462},
		{[30]uint8{0, 1, 2, 1, 1, 1, 2, 3, 2, 4, 5, 5, 8, 14, 16, 18, 11, 7, 7, 4, 4, 3, 2, 2, 1, 1, 2, 1, 0, 0}, 896},
	}
	sheerYRY10I = [2]sheerLengths{
		{[30]uint8{0, 0, 1, 0, 3, 8, 9, 12, 19, 27, 27, 40, 48, 64, 93, 89, 65, 49, 38, 26, 26, 20, 12, 9, 8, 3, 0, 0, 0, 0}, 328},
		{[30]uint8{0, 1, 0, 3, 1, 3, 3, 3, 6, 7, 7, 12, 11, 19, 23, 20, 18, 12, 12, 8, 6, 5, 4, 3, 2, 2, 2, 1, 0, 0}, 830},
	}
	sheerYBRI = [2]sheerLengths{
		{[30]uint8{0, 0, 2, 2, 2, 3, 5, 5, 7, 10, 11, 13, 15, 13, 26, 20, 16, 17, 12, 11, 9, 7, 5, 5, 3, 3, 1, 1, 0, 0}, 32},
		{[30]uint8{1, 0, 1, 0, 1, 1, 0, 2, 1, 2, 2, 2, 3, 6, 6, 5, 6, 3, 2, 2, 2, 1, 2, 0, 1, 1, 0, 0, 1, 0}, 202},
	}
	sheerBYRYI = [2]sheerLengths{
		{[30]uint8{0, 0, 2, 2, 2, 2, 6, 5, 8, 8, 12, 12, 16, 14, 24, 20, 16, 18, 12, 12, 8, 7, 5, 6, 3, 1, 2, 1, 0, 0}, 32},
		{[30]uint8{1, 0, 1, 1, 0, 2, 1, 2, 2, 3, 3, 4, 5, 4, 6, 7, 5, 4, 4, 3, 3, 2, 2, 2, 0, 1, 1, 1, 0, 0}, 186},
	}
	sheerRGBXI = [2]sheerLengths{
		{[30]uint8{0, 0, 1, 3, 2, 3, 4, 6, 16, 23, 27, 29, 24, 29, 76, 78, 29, 21, 29, 27, 23, 15, 7, 4, 3, 2, 3, 0, 0, 0}, 540},
		{[30]uint8{0, 1, 1, 2, 0, 2, 6, 4, 3, 9, 7, 12, 13, 16, 29, 32, 17, 14, 12, 7, 8, 4, 4, 6, 2, 0, 2, 1, 0, 0}, 810},
	}
)

// codes makes the table for a list of lengths.
func (l *sheerLengths) codes() *bitio.VLC {
	const (
		tableBits = 12
		middle    = 15 // The position of the first length after the longest one.
	)
	var lengths []int8
	add := func(count, length int) {
		for range count {
			lengths = append(lengths, int8(length))
		}
	}
	for i, count := range l.counts {
		if i == middle {
			add(int(l.longest), middle+1)
		}
		length := i + 1
		if i >= middle {
			length = len(l.counts) - i
		}
		add(int(count), length)
	}
	return bitio.MustVLC(tableBits, bitio.CodesFromLengths[int32](lengths, nil))
}

// sheerMode is the prediction in the rows after the first one.
type sheerMode int

const (
	sheerGradient sheerMode = iota // The prediction uses the row above.
	sheerAbove                     // The prediction is the value on the left. The value before the row is the first one above it.
	sheerConstant                  // The value before each row is always the same.
)

// sheerFormat is a pixel format of the codec.
type sheerFormat struct {
	format avutil.PixelFormat
	tables *[2]sheerLengths
	order  string // The components of a group of pixels: a, r, g, b, y, u, v.
	starts [4]int // The value before the first row for each plane.
	mode   sheerMode
	flip   uint16 // The bits of a chroma value that are different if it has no code.
}

// These are the sequences of the components.
const (
	orderRGB       = "rgb"
	orderARGB      = "argb"
	orderYUV       = "yuv"
	orderAYUV      = "ayuv"
	orderYUV422    = "yuyv"
	orderAlpha422  = "ayuayv"
	sheerFormatEnd = 20 // The size of the header.
)

// These are the values before the first row.
var (
	starts8     = [4]int{125, 128, 128, 125}
	startsOther = [4]int{110, 128, 128, 125} // A different black level.
	startsGray  = [4]int{128, 128, 128, 128}
	starts10    = [4]int{502, 512, 512, 502}
	startsRGB10 = [4]int{512, 512, 512, 512}
)

// sheerFormats are the pixel formats for the names in the header.
var sheerFormats = map[string]sheerFormat{
	" RGB":    {avutil.PixelFormatRGB0, &sheerRGB, orderRGB, startsGray, sheerGradient, 0},
	" rGB":    {avutil.PixelFormatRGB0, &sheerRGBI, orderRGB, startsGray, sheerAbove, 0},
	"ARGB":    {avutil.PixelFormatARGB, &sheerRGB, orderARGB, startsGray, sheerGradient, 0},
	"ArGB":    {avutil.PixelFormatARGB, &sheerRGBI, orderARGB, startsGray, sheerAbove, 0},
	"RGBX":    {avutil.PixelFormatGBRP10LE, &sheerRGBX, orderRGB, startsRGB10, sheerGradient, 0},
	"rGBX":    {avutil.PixelFormatGBRP10LE, &sheerRGBXI, orderRGB, startsRGB10, sheerConstant, 0},
	"ARGX":    {avutil.PixelFormatGBRAP10LE, &sheerRGBX, orderARGB, startsRGB10, sheerGradient, 0},
	"ArGX":    {avutil.PixelFormatGBRAP10LE, &sheerRGBXI, orderARGB, startsRGB10, sheerConstant, 0},
	" YBR":    {avutil.PixelFormatYUV444P, &sheerYBR, orderYUV, starts8, sheerGradient, 0},
	" YbR":    {avutil.PixelFormatYUV444P, &sheerYBR, orderYUV, startsOther, sheerGradient, 0},
	" yBR":    {avutil.PixelFormatYUV444P, &sheerYBRI, orderYUV, starts8, sheerAbove, 0},
	" ybR":    {avutil.PixelFormatYUV444P, &sheerYBRI, orderYUV, startsOther, sheerAbove, 0},
	"AYBR":    {avutil.PixelFormatYUVA444P, &sheerYBR, orderAYUV, starts8, sheerGradient, 0},
	"AYbR":    {avutil.PixelFormatYUVA444P, &sheerYBR, orderAYUV, startsOther, sheerGradient, 0},
	"AyBR":    {avutil.PixelFormatYUVA444P, &sheerYBRI, orderAYUV, starts8, sheerAbove, 0},
	"AybR":    {avutil.PixelFormatYUVA444P, &sheerYBRI, orderAYUV, startsOther, sheerAbove, 0},
	"YBR\n":   {avutil.PixelFormatYUV444P10LE, &sheerYBR10, orderYUV, starts10, sheerGradient, 0},
	"yBR\n":   {avutil.PixelFormatYUV444P10LE, &sheerYBR10I, orderYUV, starts10, sheerConstant, 0},
	"CA4p":    {avutil.PixelFormatYUVA444P10LE, &sheerYBR10, orderAYUV, starts10, sheerGradient, 0},
	"CA4i":    {avutil.PixelFormatYUVA444P10LE, &sheerYBR10I, orderAYUV, starts10, sheerConstant, 0},
	"BYRY":    {avutil.PixelFormatYUV422P, &sheerBYRY, orderYUV422, starts8, sheerGradient, 0},
	"BYRy":    {avutil.PixelFormatYUV422P, &sheerBYRYI, orderYUV422, starts8, sheerAbove, 0},
	"YbYr":    {avutil.PixelFormatYUV422P, &sheerYBYR, orderYUV422, startsGray, sheerGradient, gray},
	"C82p":    {avutil.PixelFormatYUVA422P, &sheerBYRY, orderAlpha422, starts8, sheerGradient, 0},
	"C82i":    {avutil.PixelFormatYUVA422P, &sheerBYRYI, orderAlpha422, starts8, sheerConstant, 0},
	"\xa2YRY": {avutil.PixelFormatYUV422P10LE, &sheerYRY10, orderYUV422, starts10, sheerGradient, 0},
	"\xa2YRy": {avutil.PixelFormatYUV422P10LE, &sheerYRY10I, orderYUV422, starts10, sheerConstant, 0},
	"CA2p":    {avutil.PixelFormatYUVA422P10LE, &sheerYRY10, orderAlpha422, starts10, sheerGradient, 0},
	"CA2i":    {avutil.PixelFormatYUVA422P10LE, &sheerYRY10I, orderAlpha422, starts10, sheerConstant, 0},
}

// sheer decodes SheerVideo. All pictures are independent.
type sheer struct {
	picture.Base
	name   string // The current pixel format.
	tables [2]*bitio.VLC
	values []uint16 // The values of a row in the sequence of the packet.
}

// openSheer makes the decoder of a stream.
//
// Parameters:
//   - stream: the format of the stream.
func openSheer(stream *avcodec.Parameters, _ *avutil.Options) (picture.Reader, error) {
	return &sheer{Base: picture.NewBase(stream)}, nil
}

// ReadPicture implements [picture.Reader].
func (d *sheer) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	data := packet.Data
	if len(data) <= sheerFormatEnd || string(data[:4]) != "Shir" && string(data[:4]) != "Zwak" {
		return nil, picture.Invalid("header")
	}
	name := string(data[sheerFormatEnd-4 : sheerFormatEnd])
	format, isKnown := sheerFormats[name]
	if !isKnown {
		return nil, picture.Unsupported("pixel format")
	}
	if d.name != name {
		d.name = name
		d.tables = [2]*bitio.VLC{format.tables[0].codes(), format.tables[1].codes()}
	}
	if len(data) < sheerFormatEnd+d.Stream.Width*d.Stream.Height/16 {
		return nil, picture.Invalid("size of the packet")
	}
	d.Stream.PixelFormat = format.format
	f, err := d.NewFrame()
	if err != nil {
		return nil, err
	}
	r := bitio.NewReader(data[sheerFormatEnd:])
	if f.PixelFormat.Descriptor().Component[0].Depth > 8 {
		decodeSheer(d, f, &format, &r, func(plane, y int) []uint16 { return avutil.View[uint16](picture.Row(f, plane, y)) })
	} else {
		decodeSheer(d, f, &format, &r, func(plane, y int) []uint8 { return picture.Row(f, plane, y) })
	}
	return f, nil
}

// sheerChannel is one component of a pixel format.
type sheerChannel struct {
	plane, offset, step int  // The position of the values in the frame.
	first, spacing      int  // The position of the values in the packet.
	isHalf              bool // The component has chroma subsampling.
	start               int
}

// newSheerChannels returns the components of a pixel format.
//
// Parameters:
//   - format: the pixel format.
func newSheerChannels(format *sheerFormat) []sheerChannel {
	descriptor := format.format.Descriptor()
	isRGB := descriptor.Flags&avutil.PixelRGB != 0
	size := len(format.order)
	seen := map[rune]bool{}
	var channels []sheerChannel
	for i, name := range format.order {
		if seen[name] {
			continue
		}
		seen[name] = true
		number := map[rune]int{'y': 0, 'u': 1, 'v': 2, 'r': 0, 'g': 1, 'b': 2, 'a': 3}[name]
		component := descriptor.Component[number]
		c := sheerChannel{
			plane: component.Plane, offset: component.Offset, step: component.Step, first: i, spacing: size, start: format.starts[number],
		}
		if component.Depth > 8 {
			c.step /= 2
		}
		if descriptor.ChromaShiftX > 0 && !isRGB {
			if c.isHalf = number == 1 || number == 2; !c.isHalf {
				c.spacing /= 2
			}
		}
		channels = append(channels, c)
	}
	return channels
}

// decodeSheer decodes a picture.
//
// Parameters:
//   - d: the decoder.
//   - f: the frame.
//   - format: the pixel format.
//   - r: the bitstream.
//   - row: returns a row of a plane.
func decodeSheer[T losslessvideo.Sample](d *sheer, f *avutil.Frame, format *sheerFormat, r *bitio.Reader, row func(plane, y int) []T) {
	descriptor := f.PixelFormat.Descriptor()
	size, groups := len(format.order), f.Width
	if descriptor.ChromaShiftX > 0 {
		groups = (groups + 1) / 2
	}
	if len(d.values) != size*groups {
		d.values = make([]uint16, size*groups)
	}
	depth := descriptor.Component[0].Depth
	mask := T(1<<depth - 1)
	tables := make([]*bitio.VLC, size)
	for i, name := range format.order {
		tables[i] = d.tables[1]
		if name == 'y' || name == 'r' {
			tables[i] = d.tables[0]
		}
	}
	channels := newSheerChannels(format)
	for y := range f.Height {
		isRaw := r.Flag()
		if isRaw {
			for i := range d.values {
				d.values[i] = uint16(r.Bits(depth))
			}
		} else {
			readSheer(r, d.values, tables)
			if descriptor.Flags&avutil.PixelRGB != 0 {
				joinRGB(d.values, size)
			}
		}
		for i := range channels {
			c := &channels[i]
			src, dst := d.values[c.first:], row(c.plane, y)[c.offset:]
			if isRaw {
				flip := uint16(0)
				if c.plane > 0 {
					flip = format.flip
				}
				for x := 0; len(src) > 0; x += c.step {
					dst[x] = T(src[0] ^ flip)
					src = src[min(c.spacing, len(src)):]
				}
				continue
			}
			var above []T
			start := T(c.start)
			if y > 0 && format.mode != sheerConstant {
				above = row(c.plane, y-1)[c.offset:]
				start = above[0]
			}
			if above == nil || format.mode == sheerAbove {
				addSheerLeft(dst, src, start, mask, c)
			} else {
				addSheerGradient(dst, above, src, mask, c)
			}
		}
	}
}

// readSheer reads the differences of a row.
//
// Parameters:
//   - r: the bitstream.
//   - values: gets the differences.
//   - tables: the codes for the values of a group.
func readSheer(r *bitio.Reader, values []uint16, tables []*bitio.VLC) {
	for ; len(values) >= len(tables); values = values[len(tables):] {
		for i, table := range tables {
			values[i] = uint16(r.VLC(table))
		}
	}
}

// joinRGB adds the differences of the red values to those of the green ones, and then those of the green values to the blue ones.
//
// Parameters:
//   - values: the differences of a row.
//   - size: the number of components.
func joinRGB(values []uint16, size int) {
	for ; len(values) >= size; values = values[size:] {
		pixel := values[size-3 : size : size]
		pixel[1] += pixel[0]
		pixel[2] += pixel[1]
	}
}

// addSheerLeft adds the values on the left to the differences of one component.
//
// Parameters:
//   - dst: gets the values.
//   - src: the differences.
//   - left: the value before the row.
//   - mask: the bits that a value can have.
//   - c: the component.
func addSheerLeft[T losslessvideo.Sample](dst []T, src []uint16, left, mask T, c *sheerChannel) {
	for x, i := 0, 0; i < len(src); x, i = x+c.step, i+c.spacing {
		left = (left + T(src[i])) & mask
		dst[x] = left
	}
}

// addSheerGradient adds the predictions from the row above to the differences of one component.
//
// Parameters:
//   - above: the row above.
//   - dst, src, mask, c: refer to addSheerLeft.
func addSheerGradient[T losslessvideo.Sample](dst, above []T, src []uint16, mask T, c *sheerChannel) {
	left, corner := int(above[0]), int(above[0])
	for x, i := 0, 0; i < len(src); x, i = x+c.step, i+c.spacing {
		top := int(above[x])
		prediction := (3*(top+left) - 2*corner) >> 2
		if c.isHalf {
			prediction = (left-corner)>>1 + top
		}
		left, corner = (int(src[i])+prediction)&int(mask), top
		dst[x] = T(left)
	}
}
