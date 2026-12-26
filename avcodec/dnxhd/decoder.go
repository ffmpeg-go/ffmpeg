// Decoder for VC-3 (DNxHD and DNxHR)
// Copyright (c) 2007 SmartJog S.A., Baptiste Coudurier <baptiste dot coudurier at smartjog dot com>
// Copyright (c) 2011 MirriAd Ltd
// Copyright (c) 2015 Christophe Gisquet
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

// Ported to Go from libavcodec/dnxhddec.c in FFmpeg 9.1.

// Package dnxhd contains the decoder for VC-3, which has the names DNxHD and DNxHR.
package dnxhd

import (
	"encoding/binary"
	"sync/atomic"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	picture.Register(avcodec.Descriptor{Name: "dnxhd", LongName: "VC3/DNxHD", Options: []string{"threads"}}, openDecoder)
}

// These bits are in the symbols of the codes for coefficients.
const (
	hasMoreBits = 1 << iota // The higher bits of the coefficient follow.
	hasRun                  // The number of zeros before the coefficient follows.
	flagBits    = iota
)

// decoder makes pictures from DNxHD packets.
type decoder struct {
	picture.Base
	threads picture.Threads
	space   avutil.ColorSpace // The color space if a picture does not have one.

	// These are the properties of the picture or of the field.
	*format
	depth         int // The number of bits of a sample.
	columns, rows int // The size in macroblocks.
	start         int // The position of the first row in the data.
	isInterlaced  bool
	isSecond      bool // The field has the second row of the picture.
	hasFieldBlock bool // A macroblock can have the rows of two fields in different blocks.
	hasFullChroma bool
	quantizer
}

// quantizer has the numbers for the calculation of the coefficients.
type quantizer struct {
	bias      int32 // The function adds this number before the shift, except if exact is equal to the weight.
	exact     int32
	shift     uint
	meanShift uint // The number of bits that the first coefficients do not have.
}

// openDecoder makes a decoder.
//
// Parameters: refer to [avcodec.DecoderDescriptor].
func openDecoder(stream *avcodec.Parameters, options *avutil.Options) (picture.Reader, error) {
	d := &decoder{Base: picture.NewBase(stream), threads: picture.ReadThreads(options)}
	if d.Stream.Color.Space == 0 {
		d.Stream.Color.Space = avutil.SpaceBT709
	}
	d.space = d.Stream.Color.Space
	return d, nil
}

// ReadPicture implements [picture.Reader].
func (d *decoder) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	const largestBlock = 16
	data := packet.Data
	d.isInterlaced = false
	if err := d.readHeader(data, true); err != nil {
		return nil, err
	}
	f, err := d.NewBlockFrame((d.Stream.Width+largestBlock-1)&^(largestBlock-1), d.Stream.Height)
	if err != nil {
		return nil, err
	}
	f.Width, f.Height = d.Stream.Width, d.Stream.Height
	f.Interlaced, f.TopFieldFirst = d.isInterlaced, d.isInterlaced && !d.isSecond
	isCorrect := d.decodeRows(f, data)
	if d.isInterlaced {
		data = data[d.size:]
		if err := d.readHeader(data, false); err != nil {
			f.Release()
			return nil, err
		}
		if d.Stream.Width != f.Width || d.Stream.Height != f.Height || d.Stream.PixelFormat != f.PixelFormat {
			f.Release()
			return nil, picture.Unsupported("different second field")
		}
		isCorrect = d.decodeRows(f, data) && isCorrect
	}
	if !isCorrect {
		f.Release()
		return nil, picture.Invalid("row")
	}
	return f, nil
}

// checkPrefix tells if the first bytes of a header are correct.
//
// Parameters:
//   - data: the header.
func checkPrefix(data []byte) (isVariable, isCorrect bool) {
	const leastOffset, largestOffset = 0x280, 0x2170
	if data[0] != 0 || data[1] != 0 {
		return false, false
	}
	offset, version := binary.BigEndian.Uint16(data[2:]), data[4]
	if version == 3 {
		isCorrect = offset >= leastOffset && offset <= largestOffset && offset%4 == 0
		return isCorrect, isCorrect
	}
	return false, offset == leastOffset && (version == 1 || version == 2)
}

// readHeader reads the header of a picture or of a field.
//
// Parameters:
//   - data: the data from the start of the header.
//   - isFirst: false for the second field of a picture.
func (d *decoder) readHeader(data []byte, isFirst bool) error {
	const leastSize, usualRows, mostRows, index = 0x280, 68, 512, 0x170
	if len(data) < leastSize {
		return picture.Invalid("size of the data")
	}
	isVariable, isCorrect := checkPrefix(data)
	if !isCorrect {
		return picture.Invalid("header")
	}
	wasSecond := d.isSecond
	if d.isSecond = false; data[5]&2 != 0 {
		d.isInterlaced = true
		if d.isSecond = data[5]&1 != 0; !isFirst {
			d.isSecond = !wasSecond
		}
	}
	d.hasFieldBlock = data[6]>>5&1 != 0
	height, width := int(binary.BigEndian.Uint16(data[0x18:])), int(binary.BigEndian.Uint16(data[0x1a:]))
	depth := int(data[0x21]>>5)*2 + 6
	if depth < 8 || depth > 12 {
		return picture.Invalid("number of bits")
	}
	id := binary.BigEndian.Uint32(data[0x28:])
	if d.format = formats[id]; d.format == nil {
		return picture.Unsupported("compression ID")
	}
	if d.format.depth != 0 && d.format.depth != depth {
		return picture.Invalid("number of bits")
	}
	d.depth, d.Stream.BitsPerRawSample = depth, depth
	const lowest, middle = 1274, 1271 // The compression IDs for the lowest quality of DNxHR and for the profile HQX.
	d.Stream.Profile = avcodec.KnownGrade(0)
	if id >= 1270 {
		d.Stream.Profile = avcodec.KnownGrade(int(lowest - id + 1))
	}
	spaces := [4]avutil.ColorSpace{avutil.SpaceBT709, avutil.SpaceBT2020NCL, avutil.SpaceBT2020CL, d.space}
	d.Stream.Color.Space = spaces[data[0x2c]>>1&3]
	if d.hasFullChroma = data[0x2c]>>6&1 != 0; d.hasFullChroma && depth == 8 {
		return picture.Unsupported("4:4:4 with 8 bits")
	}
	d.setFormat(data[0x2c]&1 != 0, id == middle)

	if d.format.width != 0 && d.format.width != width {
		d.Stream.SampleAspect, _ = avutil.Reduce(int64(width), int64(d.format.width), 255)
		width = d.format.width
	}
	if len(data) < d.size {
		return picture.Invalid("size of the data")
	}
	d.columns, d.rows = (width+15)>>4, int(binary.BigEndian.Uint16(data[0x16c:]))
	fields := 1
	if d.isInterlaced {
		fields = 2
		if (height+15)>>4 == d.rows {
			height *= 2
		}
	}
	if d.start = leastSize; d.rows > usualRows {
		d.start = index + 4*d.rows
	}
	if d.rows > usualRows && !isVariable || d.rows*fields > (height+15)>>4 || d.rows > mostRows || len(data) < d.start {
		return picture.Invalid("number of rows")
	}
	for i := range d.rows {
		if uint32(len(data)-d.start) < binary.BigEndian.Uint32(data[index+4*i:]) {
			return picture.Invalid("position of a row")
		}
	}
	return d.SetSize(width, height)
}

// setFormat sets the pixel format and the quantizer.
//
// Parameters:
//   - hasTransform: the colors are not RGB in a picture with complete chroma planes.
//   - isPrecise: the profile of the picture is HQX.
func (d *decoder) setFormat(hasTransform, isPrecise bool) {
	small, large := quantizer{8, 8, 4, 0}, quantizer{32, 32, 6, 0}
	switch {
	case d.hasFullChroma && d.depth == 10:
		d.quantizer, d.Stream.PixelFormat = large, avutil.PixelFormatGBRP10LE
		if hasTransform {
			d.Stream.PixelFormat = avutil.PixelFormatYUV444P10LE
		}
	case d.hasFullChroma:
		d.quantizer, d.Stream.PixelFormat = quantizer{32, 32, 4, 2}, avutil.PixelFormatGBRP12LE
		if hasTransform {
			d.Stream.PixelFormat = avutil.PixelFormatYUV444P12LE
		}
	case d.depth == 12:
		d.quantizer, d.Stream.PixelFormat = quantizer{8, 8, 4, 2}, avutil.PixelFormatYUV422P12LE
	case d.depth == 10:
		if d.quantizer = small; isPrecise {
			d.quantizer = large
		}
		d.Stream.PixelFormat = avutil.PixelFormatYUV422P10LE
	default:
		d.quantizer, d.Stream.PixelFormat = large, avutil.PixelFormatYUV422P
	}
	if d.bias < 32 {
		d.exact = -1 // No weight has this value, thus the bias is always necessary.
	}
}

// decodeRows decodes all rows of macroblocks. The result is false if one of them is damaged.
//
// Parameters:
//   - f: gets the pixels.
//   - data: the data from the start of the header.
func (d *decoder) decodeRows(f *avutil.Frame, data []byte) bool {
	const index = 0x170
	var isDamaged atomic.Bool
	d.threads.Each(d.rows, func(y int) {
		r := row{decoder: d, Reader: bitio.NewReader(data[d.start:][binary.BigEndian.Uint32(data[index+4*y:]):]), last: -1}
		for i := range r.means {
			r.means[i] = 4 << d.depth
		}
		for x := range d.columns {
			if !r.decodeMacroblock(f, x, y) {
				isDamaged.Store(true)
				return
			}
		}
	})
	return !isDamaged.Load()
}

// row decodes one row of macroblocks.
type row struct {
	*decoder
	bitio.Reader
	means [3]int32         // The first coefficients of the last block of each plane.
	last  int              // The last quantizer.
	steps [2][64]int32     // The factors for the coefficients of luma and chroma.
	list  [12]blocks.Block // The blocks of a macroblock.
}

// decodeMacroblock decodes a macroblock and writes its pixels. The result is false if the data are damaged.
//
// Parameters:
//   - f: gets the pixels.
//   - x, y: the position in macroblocks.
func (r *row) decodeMacroblock(f *avutil.Frame, x, y int) bool {
	hasFields := r.hasFieldBlock && r.Flag()
	size := 11
	if r.hasFieldBlock {
		size = 10
	}
	if q := int(r.Bits(size)); q != r.last {
		r.last = q
		for i := range r.steps[0] {
			r.steps[0][i], r.steps[1][i] = int32(q)*int32(r.luma[i]), int32(q)*int32(r.chroma[i])
		}
	}
	r.Skip(1) // The color transform of the macroblock.

	// These are the planes of the blocks in one half of a macroblock.
	order := []uint8{0, 0, 1, 2}
	if r.hasFullChroma {
		order = []uint8{0, 0, 1, 1, 2, 2}
	}
	half := len(order)
	for i := range 2 * half {
		if !r.decodeBlock(&r.list[i], int(order[i%half])) {
			return false
		}
	}
	bytes := 1
	if r.depth > 8 {
		bytes = 2
	}
	last := -1
	for i, plane := range order {
		stride := f.Linesize[plane]
		width := 16 * bytes // The width of a macroblock in bytes.
		if plane != 0 && !r.hasFullChroma {
			width /= 2
		}
		dst := f.Data[plane][x*width:]
		if r.isSecond {
			dst = dst[stride:]
		}
		if r.isInterlaced {
			stride *= 2
		}
		dst = dst[16*y*stride:]
		if int(plane) == last {
			dst = dst[8*bytes:]
		}
		last = int(plane)
		lower := 8 * stride
		if hasFields {
			stride *= 2
			lower = f.Linesize[plane]
		}
		r.write(dst, stride, &r.list[i])
		r.write(dst[lower:], stride, &r.list[half+i])
	}
	return true
}

// write transforms a block and writes its pixels.
//
// Parameters:
//   - dst: the pixels.
//   - stride: the distance between two rows, in bytes.
//   - b: the coefficients.
func (r *row) write(dst []byte, stride int, b *blocks.Block) {
	switch r.depth {
	case 12:
		blocks.Deep12.Write(avutil.View[uint16](dst), stride/2, b)
	case 10:
		blocks.Deep10.Write(avutil.View[uint16](dst), stride/2, b)
	default:
		blocks.Inverse.Best(b)
		blocks.Write.Best(dst, stride, b)
	}
}

// decodeBlock reads the coefficients of a block. The result is false if the data are damaged.
//
// Parameters:
//   - b: gets the coefficients.
//   - plane: the number of the plane.
func (r *row) decodeBlock(b *blocks.Block, plane int) bool {
	*b = blocks.Block{}
	steps, weights := &r.steps[0], r.luma
	if plane != 0 {
		steps, weights = &r.steps[1], r.chroma
	}
	size := r.VLC(r.format.means)
	if size < 0 {
		return false
	}
	if size > 0 {
		difference := int32(r.Bits(int(size)))
		if difference>>(size-1) == 0 {
			difference -= 1<<size - 1
		}
		r.means[plane] += difference << r.meanShift
	}
	b[0] = int16(r.means[plane])
	for i := 0; ; {
		symbol := r.VLC(r.levels)
		if symbol <= 0 {
			return symbol == 0
		}
		level, isNegative := symbol>>flagBits, r.Flag()
		if symbol&hasMoreBits != 0 {
			level += int32(r.Bits(r.indexBits)) << 7
		}
		if symbol&hasRun != 0 {
			run := r.VLC(r.runs)
			if run < 0 {
				return false
			}
			i += int(run)
		}
		if i++; i >= len(b) {
			return false
		}
		level = level*steps[i] + steps[i]>>1
		if int32(weights[i]) != r.exact {
			level += r.bias
		}
		if level >>= r.shift; isNegative {
			level = -level
		}
		b[blocks.Zigzag[i]] = int16(level)
	}
}
