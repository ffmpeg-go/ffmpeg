// Dxtory decoder
// Copyright (c) 2011 Konstantin Shishkov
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

// Ported to Go from libavcodec/dxtory.c in FFmpeg 9.1.

package capture

import (
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// dxtoryKind is the method for a picture.
type dxtoryKind struct {
	format    avutil.PixelFormat // The format of a picture without compression.
	coded     avutil.PixelFormat // The format of a picture with codes.
	pixelSize int                // The number of bytes in a pixel without compression, or zero for a planar format.
	block     int                // The number of columns and rows with the same chroma value, for a planar format.
	depth     [3]int             // The number of bits of each component in a picture with codes.
}

// dxtoryKinds are the methods for the values in the header.
var dxtoryKinds = map[byte]dxtoryKind{
	0x01: {avutil.PixelFormatBGR24, avutil.PixelFormatBGR24, 3, 0, [3]int{8, 8, 8}},
	0x02: {avutil.PixelFormatYUV420P, avutil.PixelFormatYUV420P, 0, 2, [3]int{8, 8, 8}},
	0x03: {avutil.PixelFormatYUV410P, avutil.PixelFormatYUV410P, 0, 4, [3]int{8, 8, 8}},
	0x04: {avutil.PixelFormatYUV444P, avutil.PixelFormatYUV444P, 0, 1, [3]int{8, 8, 8}},
	0x17: {avutil.PixelFormatRGB565LE, avutil.PixelFormatRGB24, 2, 0, [3]int{5, 6, 5}},
	0x18: {avutil.PixelFormatRGB555LE, avutil.PixelFormatRGB24, 2, 0, [3]int{5, 5, 5}},
	0x19: {avutil.PixelFormatRGB555LE, avutil.PixelFormatRGB24, 2, 0, [3]int{5, 5, 5}},
}

// dxtory decodes the codec of the program Dxtory. All pictures are independent.
type dxtory struct {
	picture.Base
	threshold int // The percentage of the data that can be missing. It is the option discard_damaged_percentage.
}

// openDxtory makes the decoder of a stream.
//
// Parameters:
//   - stream: the format of the stream.
func openDxtory(stream *avcodec.Parameters, _ *avutil.Options) (picture.Reader, error) {
	const usual = 95
	return &dxtory{picture.NewBase(stream), usual}, nil
}

// ReadPicture implements [picture.Reader].
func (d *dxtory) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	const (
		headerSize = 16
		isFlipped  = 0x20
		isCoded    = 0x08
		always     = 0x01
	)
	data := packet.Data
	if len(data) < headerSize {
		return nil, picture.Invalid("size of the packet")
	}
	kind, isKnown := dxtoryKinds[data[0]]
	if flags := data[3]; !isKnown || data[1] != 0 || data[2] != 0 || flags&^(isFlipped|isCoded) != always {
		return nil, picture.Unsupported("type of the picture")
	}
	flipped, coded := data[3]&isFlipped != 0, data[3]&isCoded != 0
	data = data[headerSize:]

	d.Stream.PixelFormat = kind.format
	var slices [][]byte
	var err error
	if coded {
		d.Stream.PixelFormat = kind.coded
		if slices, err = d.findSlices(data); err != nil {
			return nil, err
		}
	} else if size, err := avutil.ImageSize(kind.format, d.Stream.Width, d.Stream.Height); err != nil || len(data) < size {
		return nil, picture.Invalid("size of the packet")
	}
	f, err := d.NewFrame()
	if err != nil {
		return nil, err
	}
	image := dxtoryImage{kind: kind, frame: f}
	for i := range f.PixelFormat.Descriptor().Planes() {
		image.planes[i] = newPlane(f, i, flipped)
	}
	switch {
	case coded:
		err = image.decodeSlices(slices)
	case kind.pixelSize > 0:
		copyRows(f, data, f.Width*kind.pixelSize, flipped)
	default:
		image.copyBlocks(data)
	}
	if err != nil {
		f.Release()
		return nil, err
	}
	return f, nil
}

// findSlices divides a packet with codes into slices. A slice that is not in the packet is nil.
//
// Parameters:
//   - data: the packet after the header.
func (d *dxtory) findSlices(data []byte) ([][]byte, error) {
	const (
		alignment  = 16
		headerSize = 16 // The size of the header of a slice.
	)
	r := bitio.NewBytes(data)
	slices := make([][]byte, r.Little16())
	start := (len(slices)*4 + 2 + alignment - 1) &^ (alignment - 1)
	if len(data) < start {
		return nil, picture.Invalid("size of the packet")
	}
	if len(slices) == 0 {
		return nil, picture.Unsupported("number of slices")
	}
	smallest := headerSize + d.Stream.Width*d.Stream.Height/(8*len(slices))
	for i := range slices {
		size := int(r.Little32())
		if size <= smallest {
			return nil, picture.Invalid("size of a slice")
		}
		if start+size <= len(data) {
			slices[i] = data[start+headerSize:][:size-headerSize]
		}
		start += size
	}
	if start-d.threshold*start/100 > len(data) {
		return nil, picture.Invalid("size of the packet")
	}
	return slices, nil
}

// dxtoryImage is the picture of a packet.
type dxtoryImage struct {
	kind   dxtoryKind
	frame  *avutil.Frame
	planes [3]plane
}

// copyBlocks reads a planar picture without compression.
//
// Parameters:
//   - src: the blocks. The luma values of a block are before its chroma values.
func (m *dxtoryImage) copyBlocks(src []byte) {
	r := bitio.NewBytes(src)
	size := m.kind.block
	width, height := m.frame.Width&^(size-1), m.frame.Height&^(size-1)
	right, bottom := m.frame.Width-width, m.frame.Height-height
	last := (m.frame.Width+size-1)/size - 1 // The position of the last chroma value.
	var luma [4][]byte
	var u, v []byte
	setRows := func(y, count int) {
		for i := range count {
			luma[i] = m.planes[0].row(y + i)
		}
		u, v = m.planes[1].row(y/size), m.planes[2].row(y/size)
	}
	readChroma := func(x int) { u[x], v[x] = r.Byte()+gray, r.Byte()+gray }

	for y := 0; y < height; y += size {
		setRows(y, size)
		for x := 0; x < width; x += size {
			for i := range size {
				r.Read(luma[i][x:][:size])
			}
			readChroma(x / size)
		}
		if right > 0 {
			x := width
			if size == 2 {
				x++ // FFmpeg writes the last column at an incorrect position.
			}
			for i := range size {
				r.Read(luma[i][x:][:right])
			}
			readChroma(last)
		}
	}
	if bottom == 0 {
		return
	}
	setRows(height, bottom)
	if size == 2 {
		for x := 0; x < width; x += size {
			// In FFmpeg, the chroma values are also the luma values.
			group := r.Next(4)
			copy(luma[0][x:][:size], group)
			u[x/size], v[x/size] = group[0]+gray, group[1]+gray
		}
		if right > 0 {
			luma[0][width] = r.Byte()
			readChroma(last)
		}
		return
	}
	for x := 0; x < width; x += size {
		for i := range bottom {
			r.Read(luma[i][x:][:size])
		}
		readChroma(x / size)
	}
	if right > 0 {
		for x := range right { // The positions are those of FFmpeg.
			for i := range bottom {
				r.Read(luma[i][x:][:size])
			}
		}
		readChroma(last)
	}
}

// history has the last different values of a component. The newest one is in the lowest byte.
type history uint64

// newHistory returns the first history of a slice.
//
// Parameters:
//   - depth: the number of bits of a value.
func newHistory(depth int) history {
	switch depth {
	case 5:
		return 0x1f18100800
	case 6:
		return 0x3f3020100800
	}
	return 0xffc0a08060402000
}

// read decodes one value. A code has a number of ones that gives the position in the history. If there are none, the value
// follows.
//
// Parameters:
//   - r: the bitstream.
//   - depth: the number of bits of a value. It is also the largest number of ones.
func (h *history) read(r *bitio.LittleReader, depth int) byte {
	const size = 8 // The number of bits of a value in the history.
	window := r.Peek(1 + size)
	ones := bits.TrailingZeros32(^window)
	if ones == 0 {
		value := byte(window >> 1 & (1<<depth - 1))
		r.Skip(1 + depth)
		*h = *h<<size | history(value)
		return value
	}
	if ones < depth {
		r.Skip(ones + 1)
	} else {
		ones = depth
		r.Skip(depth)
	}
	shift := uint(size*(ones-1)) & 63
	value := *h >> shift & 0xff
	newer := history(1)<<shift - 1 // The values that move by one position.
	*h = *h&^(newer<<size|0xff) | *h&newer<<size | value
	return byte(value)
}

// decodeSlices decodes a picture with codes.
//
// Parameters:
//   - slices: the data of each slice.
func (m *dxtoryImage) decodeSlices(slices [][]byte) error {
	line := 0
	for _, data := range slices {
		if data == nil {
			return picture.Invalid("size of a slice")
		}
		r := bitio.NewLittleReader(data)
		var values [3]history
		for i, depth := range m.kind.depth {
			values[i] = newHistory(depth)
		}
		if m.kind.block > 1 {
			line += m.decodeBlocks(&r, line, &values)
		} else {
			line += m.decodePixels(&r, line, &values)
		}
	}
	return nil
}

// decodePixels decodes a slice in which each pixel has three values. It returns the number of rows.
//
// Parameters:
//   - r: the bitstream.
//   - line: the first row.
//   - values: the history of each component.
func (m *dxtoryImage) decodePixels(r *bitio.LittleReader, line int, values *[3]history) int {
	width := m.frame.Width
	y := line
	for ; y < m.frame.Height && r.Left() >= 3*width; y++ {
		row := m.planes[0].row(y)
		switch {
		case m.kind.block > 0:
			u, v := m.planes[1].row(y)[:width], m.planes[2].row(y)[:width]
			for x := range row[:width] {
				row[x] = values[0].read(r, 8)
				u[x] = values[1].read(r, 8) ^ gray
				v[x] = values[2].read(r, 8) ^ gray
			}
		case m.kind.pixelSize == 3:
			for row = row[:3*width]; len(row) >= 3; row = row[3:] {
				row[0], row[1], row[2] = values[0].read(r, 8), values[1].read(r, 8), values[2].read(r, 8)
			}
		default:
			green := m.kind.depth[1]
			for row = row[:3*width]; len(row) >= 3; row = row[3:] {
				b, g, a := values[0].read(r, 5), values[1].read(r, green), values[2].read(r, 5)
				// The high bits of a value are also its new low bits.
				row[0], row[1], row[2] = a<<3|a>>2, g<<(8-green)|g>>(2*green-8), b<<3|b>>2
			}
		}
	}
	return y - line
}

// decodeBlocks is [dxtoryImage.decodePixels] for a picture with chroma subsampling.
//
// Parameters: refer to decodePixels.
func (m *dxtoryImage) decodeBlocks(r *bitio.LittleReader, line int, values *[3]history) int {
	size := m.kind.block
	left := m.frame.Height - line
	width := m.frame.Width &^ (size - 1)
	right, bottom := m.frame.Width-width, m.frame.Height%size
	last := (m.frame.Width+size-1)/size - 1 // The position of the last chroma value.

	// readBlock decodes one block with a number of columns and rows.
	readBlock := func(top, x, columns, rows, chroma int) {
		for i := range rows {
			row := m.planes[0].row(top + i)[x:][:columns]
			for j := range row {
				row[j] = values[0].read(r, 8)
			}
		}
		m.planes[1].row(top / size)[chroma] = values[1].read(r, 8) ^ gray
		m.planes[2].row(top / size)[chroma] = values[2].read(r, 8) ^ gray
	}

	smallest := (size*size+2)*width/size + size*right // The number of bits, if each value has one bit.
	if right > 0 {
		smallest += 2
	}
	y := 0
	for ; y <= left-size && r.Left() >= smallest; y += size {
		for x := 0; x < width; x += size {
			readBlock(line+y, x, size, size, x/size)
		}
		if right > 0 {
			readBlock(line+y, width, right, size, last)
		}
	}
	if bottom == 0 || size == 4 && y+bottom != left {
		return y
	}
	// The rows below the last complete block. FFmpeg also reads values for columns that do not exist.
	columns := size
	if size == 2 {
		columns = 1
	}
	x := 0
	for ; x < m.frame.Width; x += size {
		readBlock(line+y, x, columns, bottom, x/size)
	}
	if right > 0 {
		readBlock(line+y, x, right, bottom, last)
	}
	if size == 4 {
		y += bottom
	}
	return y
}
