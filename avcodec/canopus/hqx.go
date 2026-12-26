// Canopus HQX decoder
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

// Ported to Go from libavcodec/hqx.c and libavcodec/hqxdsp.c in FFmpeg 9.1.

package canopus

import (
	"encoding/binary"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// hqxSlices is the number of slices in a picture of HQX.
const hqxSlices = 16

// hqxFormats has the formats of the pictures with the positions of the blocks.
var hqxFormats = [...]struct {
	format avutil.PixelFormat
	places []place
}{
	{avutil.PixelFormatYUV422P16LE, newPlaces(1, 0, 2, 1)},
	{avutil.PixelFormatYUV444P16LE, newPlaces(0, 0, 2, 1)},
	{avutil.PixelFormatYUVA422P16LE, newPlaces(1, 3, 0, 2, 1)},
	{avutil.PixelFormatYUVA444P16LE, newPlaces(0, 3, 0, 2, 1)},
}

// hqx decodes HQX. All pictures are independent. The samples have 12 bits, and the decoder makes them 16 bits long.
type hqx struct {
	reader
	*hqxTables
	threads picture.Threads
	hqxHeader
}

// hqxHeader has the data from the header of the picture.
type hqxHeader struct {
	isInterlaced bool
	places       []place
	precision    int // The number of bits of a mean value.
}

// openHQX makes the decoder of a stream.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: the options.
func openHQX(stream *avcodec.Parameters, options *avutil.Options) (picture.Reader, error) {
	return &hqx{reader: reader{picture.NewBase(stream)}, hqxTables: newHQXTables(), threads: picture.ReadThreads(options)}, nil
}

// ReadPicture implements [picture.Reader].
func (d *hqx) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	const (
		headerSize = 59
		// damaged is the part of the macroblocks, in percent, that can have no data.
		damaged = 95
	)
	data, err := d.readInfo(packet.Data)
	if err != nil {
		return nil, err
	}
	if len(data) < headerSize || string(data[:2]) != "HQ" {
		return nil, picture.Invalid("header")
	}
	format := int(data[2] & 7)
	precision := int(data[3] & 3)
	if precision == 0 {
		return nil, picture.Invalid("precision of the mean values")
	}
	d.precision = precision + 8
	width, height := int(binary.BigEndian.Uint16(data[4:])), int(binary.BigEndian.Uint16(data[6:]))
	if err := d.SetSize(width, height); err != nil {
		return nil, err
	}
	columns, rows := countParts(width, macroblockSize), countParts(height, macroblockSize)
	// A macroblock has 2 bits or more.
	if columns*rows*(100-damaged)/100 > 4*len(packet.Data) {
		return nil, picture.Invalid("size of the packet")
	}
	if format >= len(hqxFormats) {
		return nil, picture.Invalid("format")
	}
	d.isInterlaced = data[2]&0x80 == 0
	d.places = hqxFormats[format].places
	d.Stream.PixelFormat = hqxFormats[format].format
	f, err := d.NewBlockFrame(d.Stream.Width, d.Stream.Height)
	if err != nil {
		return nil, err
	}
	o := newOrder(columns, rows)
	d.threads.Each(hqxSlices, func(slice int) {
		offsets := bitio.NewBytes(data[8+3*slice:])
		first, last := int(offsets.Big24()), int(offsets.Big24())
		if first < headerSize || first >= last || last > len(data) {
			return // The macroblocks of this slice have no data.
		}
		r := bitio.NewReader(data[first:last])
		o.each(slice, func(column, row int) { d.readMacroblock(f, &r, column*macroblockSize, row*macroblockSize) })
	})
	return f, nil
}

// readMacroblock reads a macroblock and writes it to the picture.
//
// Parameters:
//   - f: the picture.
//   - r: the bitstream.
//   - x, y: the position of the macroblock in the picture.
func (d *hqx) readMacroblock(f *avutil.Frame, r *bitio.Reader, x, y int) {
	const black = -0x800
	pattern := 1<<len(d.places) - 1
	if d.places[0].plane != 0 {
		pattern = readPattern(r, d.places) // Only the formats with alpha have a pattern.
	}
	isInterlaced := pattern != 0 && d.isInterlaced && r.Flag()
	var quantizers *[4]int32
	if pattern != 0 {
		quantizers = &hqxQuantizers[r.Bits(4)]
	}
	var list [16][64]int16
	mean := int32(0)
	for i := range d.places {
		if d.places[i].index == 0 {
			mean = 0
		}
		if pattern>>i&1 == 0 {
			list[i][0] = black
			continue
		}
		mean += r.VLC(d.means[d.precision-9])
		list[i][0] = int16(mean<<(16-d.precision)) >> 4
		d.readCoefficients(r, &list[i], quantizers[r.Bits(2)])
	}
	for i := range d.places {
		p := &d.places[i]
		samples := avutil.View[uint16](f.Data[p.plane])
		offset, stride := p.find(x, y, f.Linesize[p.plane]/2, isInterlaced)
		weights := &lumaWeights
		if p.isChroma() {
			weights = &chromaWeights
		}
		transformHQX(&list[i], weights, samples[offset:], stride)
	}
}

// readCoefficients reads the coefficients of a block.
//
// Parameters:
//   - r: the bitstream.
//   - block: gets the coefficients.
//   - quantizer: the quantizer. It also selects the codes.
func (d *hqx) readCoefficients(r *bitio.Reader, block *[64]int16, quantizer int32) {
	codes := d.coefficients[min(max(bits.Len32(uint32(quantizer))-3, 0), len(d.coefficients)-1)]
	for position := 0; position < len(block)-1; {
		level, distance := readCoefficient(r, codes)
		if position += distance; position >= len(block) {
			return
		}
		block[blocks.Zigzag[position]&63] = int16(level * quantizer)
	}
}

// countParts returns the number of parts that cover a size. The last part can be smaller.
//
// Parameters:
//   - size: the size.
//   - part: the size of a part, or the number of parts for the size of a part.
func countParts(size, part int) int { return (size + part - 1) / part }

// order finds the macroblocks of a slice. The picture has groups of macroblocks, and a slice has macroblocks from all groups.
type order struct {
	columns, rows           int // The size of the picture in macroblocks.
	groupWidth, groupHeight int // The size of a group.
	lastColumn, lastRow     int // The start of the smaller groups at the right and at the bottom.
	tiles                   int // The number of macroblocks that a slice takes one after the other.
}

// newOrder returns the sequence of the macroblocks for a size of the picture.
//
// Parameters:
//   - columns, rows: the size of the picture in macroblocks.
func newOrder(columns, rows int) order {
	const (
		groups   = 5
		tileSize = 480
	)
	o := order{columns: columns, rows: rows, groupWidth: countParts(columns, groups), groupHeight: countParts(rows, groups)}
	o.lastColumn = columns / o.groupWidth * o.groupWidth
	o.lastRow = rows / o.groupHeight * o.groupHeight
	o.tiles = countParts(columns*rows, tileSize)
	return o
}

// each calls a function with the position of each macroblock of a slice.
//
// Parameters:
//   - slice: the number of the slice.
//   - read: gets the column and the row of the macroblock.
func (o *order) each(slice int, read func(column, row int)) {
	shuffle := [hqxSlices]int{0, 5, 11, 14, 2, 7, 9, 13, 1, 4, 10, 15, 3, 6, 8, 12}
	step := hqxSlices * o.tiles
	count := o.columns * o.rows
	whole := count / step // The number of steps that have macroblocks for all slices.
	for tile := range o.tiles {
		for i := range whole {
			o.find(tile+step*i+o.tiles*shuffle[(i+slice)%hqxSlices], read)
		}
		if number := slice*o.tiles + tile; number < count%step {
			o.find(number+step*whole, read)
		}
	}
}

// find calls a function with the position of a macroblock.
//
// Parameters:
//   - number: the number of the macroblock. The numbers go through the rows of a group, and then to the next group.
//   - read: gets the column and the row of the macroblock.
func (o *order) find(number int, read func(column, row int)) {
	band := o.groupHeight * o.columns // The number of macroblocks in a row of groups.
	row := number / band * o.groupHeight
	number %= band
	height, width := o.groupHeight, o.groupWidth
	if row >= o.lastRow {
		height = o.rows - o.lastRow
	}
	column := number / (height * width) * width
	number %= height * width
	if column >= o.lastColumn {
		width = o.columns - o.lastColumn
	}
	read(column+number%width, row+number/width)
}

// transformHQX does the inverse transform of a block and writes the samples.
//
// Parameters:
//   - block: the coefficients. The function changes them.
//   - weights: the weights of the coefficients.
//   - dst: gets the samples.
//   - stride: the distance between two rows.
func transformHQX(block *[64]int16, weights *[64]uint8, dst []uint16, stride int) {
	for i := range 8 {
		column, w := (*[57]int16)(block[i:]), (*[57]uint8)(weights[i:])
		s0, s1 := int32(column[0])*int32(w[0]), int32(column[8])*int32(w[8])
		s2, s3 := int32(column[16])*int32(w[16]), int32(column[24])*int32(w[24])
		s4, s5 := int32(column[32])*int32(w[32]), int32(column[40])*int32(w[40])
		s6, s7 := int32(column[48])*int32(w[48]), int32(column[56])*int32(w[56])
		o0, o1, o2, o3 := transformHQXOdd(s1, s3, s5, s7, 15)
		a, b := (s2*8867-s6*21407)>>14, (s6*8867+s2*21407)>>14
		difference := s0>>1 - s4>>1
		sum := s4>>1*2 + difference
		e0, e1, e2, e3 := sum-b>>1+b>>1*2, difference-a>>1+a>>1*2, difference-a>>1, sum-b>>1
		column[0], column[56] = int16(e0+o0), int16(e0-o0)
		column[8], column[48] = int16(e1+o1), int16(e1-o1)
		column[16], column[40] = int16(e2+o2), int16(e2-o2)
		column[24], column[32] = int16(e3+o3), int16(e3-o3)
	}
	for y := range 8 {
		src, row := (*[8]int16)(block[y*8:]), (*[8]uint16)(dst[y*stride:])
		s0, s1, s2, s3 := int32(src[0]), int32(src[1]), int32(src[2]), int32(src[3])
		s4, s5, s6, s7 := int32(src[4]), int32(src[5]), int32(src[6]), int32(src[7])
		o0, o1, o2, o3 := transformHQXOdd(s1, s3, s5, s7, 14)
		a, b := (s2*8867-s6*21407)>>14, (s6*8867+s2*21407)>>14
		e0, e1, e2, e3 := s0+s4+b, s0-s4+a, s0-s4-a, s0+s4-b
		row[0], row[7] = expand(e0+o0), expand(e0-o0)
		row[1], row[6] = expand(e1+o1), expand(e1-o1)
		row[2], row[5] = expand(e2+o2), expand(e2-o2)
		row[3], row[4] = expand(e3+o3), expand(e3-o3)
	}
}

// transformHQXOdd does the part of the inverse transform for the odd coefficients.
//
// Parameters:
//   - s1, s3, s5, s7: the coefficients.
//   - shift: the right shift of the products.
func transformHQXOdd(s1, s3, s5, s7 int32, shift uint) (o0, o1, o2, o3 int32) {
	a, b := (s3*19266+s5*12873)>>shift, (s5*19266-s3*12873)>>shift
	c, d := (s7*4520+s1*22725)>>shift-a, (s1*4520-s7*22725)>>shift-b
	return a*2 + c, (c + d) * 11585 >> 14, (c - d) * 11585 >> 14, b*2 + d
}

// expand returns a sample with 16 bits.
//
// Parameters:
//   - v: the result of the inverse transform, with 12 bits and 3 bits for the rounding.
func expand(v int32) uint16 {
	const most = 1<<12 - 1
	sample := uint16(min(max(int32(int16((v+4)>>3))+0x800, 0), most))
	return sample<<4 | sample>>8
}
