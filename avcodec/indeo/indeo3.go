// Intel Indeo 3 decoder
// Copyright (c) 2009 - 2011 Maxim Poliakovski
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

// Ported to Go from libavcodec/indeo3.c in FFmpeg 9.1.

package indeo

import (
	"encoding/binary"
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// The limits of the size of a picture in Indeo 3.
const (
	indeo3Smallest  = 16
	indeo3MaxWidth  = 640
	indeo3MaxHeight = 480
)

// indeo3 decodes Indeo 3. A sample has 7 bits. A plane is divided into cells by a binary tree, and a cell has vectors with the
// differences to the row above or to the previous picture.
type indeo3 struct {
	picture.Base
	*indeo3Tables
	planes      [3]indeo3Plane
	width       int // The size of the planes.
	height      int
	current     int      // The number of the buffers that get the picture. The other ones have the reference.
	setOffset   int      // The number of the first set of differences.
	alternative [16]byte // The two sets of the modes with alternating sets.

	// The data of the current plane. The bits of the tree and the bytes of the cells are mixed: the bytes of a cell start after
	// the byte with the bits that select it, and the next bits are after the cell.
	r           bitio.Reader
	data        []byte
	vectors     []byte
	position    int  // The position of the next cell in the data.
	pendingSkip int  // The number of bits of the cells that the reader must skip after the current byte.
	mustSkip    bool // The current byte has bits for more than one cell.
}

// indeo3Plane has two buffers for a plane. A buffer has one row above the picture.
type indeo3Plane struct {
	width, height, stride int
	buffers               [2][]byte
}

// indeo3Tables has the tables of the decoder.
type indeo3Tables struct {
	sets *[24]deltaSet
	// steps changes the samples of a prediction to the nearest value that a set with large differences uses.
	steps [8][128]byte
}

// newIndeo3Tables makes the tables when the first stream needs them.
var newIndeo3Tables = sync.OnceValue(func() *indeo3Tables {
	t := &indeo3Tables{sets: newDeltaSets()}
	offsets, deltas := [8]int{1, 1, 2, -3, -3, 3, 4, 4}, [8]int{0, 1, 0, 4, 4, 1, 0, 1}
	for i := range t.steps {
		step := i + 2
		for j := range t.steps[i] {
			v := (j+offsets[i])/step*step + deltas[i]
			if v >= 128 {
				v -= step
			}
			t.steps[i][j] = byte(v)
		}
	}
	// These values are not on the same rule, for compatibility with the decoder of Intel.
	t.steps[1][119], t.steps[1][120] = 118, 118
	t.steps[1][7] = 10
	t.steps[4][8] = 10
	return t
})

// openIndeo3 makes the decoder of a stream.
//
// Parameters:
//   - stream: the format of the stream.
func openIndeo3(stream *avcodec.Parameters, _ *avutil.Options) (picture.Reader, error) {
	d := &indeo3{Base: picture.NewBase(stream), indeo3Tables: newIndeo3Tables()}
	d.Stream.PixelFormat = avutil.PixelFormatYUV410P
	return d, d.allocate((stream.Width+1)&^1, (stream.Height+1)&^1)
}

// allocate makes new buffers.
//
// Parameters:
//   - width, height: the size of the picture.
func (d *indeo3) allocate(width, height int) error {
	if width < indeo3Smallest || width > indeo3MaxWidth || height < indeo3Smallest || height > indeo3MaxHeight {
		return picture.Invalid("size of the picture")
	}
	d.width, d.height = width, height
	for i := range d.planes {
		p := &d.planes[i]
		p.width, p.height = width, height
		if i > 0 {
			p.width, p.height = (width>>2+3)&^3, (height>>2+3)&^3
		}
		p.stride = (p.width + 15) &^ 15
		for j := range p.buffers {
			p.buffers[j] = make([]byte, p.stride*(p.height+1))
			for x := range p.stride {
				p.buffers[j][x] = gray / 2
			}
		}
	}
	return nil
}

// ReadPicture implements [picture.Reader].
func (d *indeo3) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	planes, err := d.readHeader(packet.Data)
	if err != nil || planes[0] == nil {
		return nil, err
	}
	f, err := d.NewFrame()
	if err != nil {
		return nil, err
	}
	for i := range planes {
		if err := d.readPlane(&d.planes[i], planes[i], i > 0); err != nil {
			f.Release()
			return nil, err
		}
	}
	for i := range d.planes {
		d.planes[i].copyTo(f, i, d.current)
	}
	return f, nil
}

// readHeader reads the headers of a packet. It returns the data of the planes, or nothing if the packet has no picture.
//
// Parameters:
//   - packet: the data of the packet.
func (d *indeo3) readHeader(packet []byte) (planes [3][]byte, err error) {
	const (
		outerSize  = 16
		headerSize = 48
		version    = 32
		magic      = 0x46524d48 // "FRMH"
		emptySize  = 16         // The size in a packet that has no picture.
		// These flags are for features that no known file uses: samples with 8 bits, and motion vectors with half pixels.
		notSupported = 1<<1 | 1<<4 | 1<<5
		// second is the flag for the number of the buffer.
		secondBit = 9
	)
	b := bitio.NewBytes(packet)
	number, unknown, checksum, size := b.Little32(), b.Little32(), b.Little32(), b.Little32()
	if number^unknown^size^magic != checksum {
		return planes, picture.Invalid("checksum")
	}
	if b.Little16() != version {
		return planes, picture.Invalid("version")
	}
	flags := b.Little16()
	dataSize := int((b.Little32() + 7) >> 3)
	d.setOffset = int(b.Byte())
	if dataSize == emptySize {
		return planes, nil
	}
	data := packet[min(outerSize, len(packet)):]
	data = data[:min(dataSize, len(data))]
	b.Skip(3)
	height, width := int(b.Little16()), int(b.Little16())
	if err := avutil.CheckImageSize(width, height); err != nil {
		return planes, err
	}
	if width != d.width || height != d.height {
		if width&3 != 0 || height&3 != 0 {
			return planes, picture.Invalid("size of the picture")
		}
		if err := d.allocate(width, height); err != nil {
			return planes, err
		}
		if err := d.SetSize(width, height); err != nil {
			return planes, err
		}
	}
	// The order in the header is Y, V, U. The planes can have a different order in the data.
	var starts [3]int
	for _, i := range [3]int{0, 2, 1} {
		starts[i] = int(b.Little32())
	}
	b.Skip(4)
	b.Read(d.alternative[:])
	for i, start := range starts {
		if start < headerSize || start >= len(data)-emptySize {
			return planes, picture.Invalid("position of a plane")
		}
		end := len(data)
		for _, other := range starts {
			if other > start {
				end = min(end, other)
			}
		}
		planes[i] = data[start:end]
	}
	if flags&notSupported != 0 {
		return planes, picture.Unsupported("format of the samples or of the motion vectors")
	}
	d.current = int(flags >> secondBit & 1)
	return planes, nil
}

// copyTo writes the samples with 8 bits to a frame.
//
// Parameters:
//   - f: gets the samples.
//   - number: the number of the plane.
//   - buffer: the number of the buffer.
func (p *indeo3Plane) copyTo(f *avutil.Frame, number, buffer int) {
	const low = 0x7f7f7f7f7f7f7f7f
	height := min(p.height, f.PixelFormat.Descriptor().PlaneHeight(number, f.Height))
	for y := range height {
		row, src := picture.Row(f, number, y), p.buffers[buffer][(y+1)*p.stride:]
		for x := 0; x < p.width; x += 8 {
			binary.LittleEndian.PutUint64(row[x:], binary.LittleEndian.Uint64(src[x:])&low<<1)
		}
	}
}

// cell is a rectangle in a plane. All numbers are for blocks with four rows and columns.
type cell struct {
	x, y, width, height int
	hasVector           bool // The prediction is from the previous picture. If not, it is the row above.
	moveX, moveY        int
	isLeafTree          bool // The bits of the tree divide the cell into cells with data. If not, they select the prediction.
}

// readPlane reads a plane.
//
// Parameters:
//   - p: the plane.
//   - data: the data.
//   - isChroma: true for a plane with chroma.
func (d *indeo3) readPlane(p *indeo3Plane, data []byte, isChroma bool) error {
	const (
		mostVectors = 256
		mostLevels  = 20
		lumaStrip   = 40
		chromaStrip = 10
	)
	b := bitio.NewBytes(data)
	count := int(b.Little32())
	if count > mostVectors || 2*count > b.Left() {
		return picture.Invalid("number of motion vectors")
	}
	d.vectors = b.Next(2 * count)
	d.data = b.Rest()
	d.r = bitio.NewReader(d.data)
	d.pendingSkip, d.mustSkip = 0, false
	strip := lumaStrip
	if isChroma {
		strip = chromaStrip
	}
	return d.readTree(p, cell{width: p.width >> 2, height: p.height >> 2}, mostLevels, strip)
}

// The codes of the binary tree.
const (
	splitRows    = iota // The cell is divided into an upper part and a lower part.
	splitColumns        // The cell is divided into a left part and a right part.
	treeNull            // The prediction is the row above, or a cell has no differences.
	treeData            // The prediction has a motion vector, or a cell has data.
)

// readTreeCode reads a code of the binary tree.
func (d *indeo3) readTreeCode() uint32 {
	if d.mustSkip && d.r.Position()&7 == 0 {
		d.r.Skip(d.pendingSkip)
		d.pendingSkip, d.mustSkip = 0, false
	}
	return d.r.Bits(2)
}

// findData finds the bytes that are after the bits of the tree.
func (d *indeo3) findData() {
	if !d.mustSkip {
		d.position = (d.r.Position() + 7) >> 3
	}
}

// skipData goes to the bytes after the data of a cell.
//
// Parameters:
//   - size: the number of bytes.
func (d *indeo3) skipData(size int) {
	d.position += size
	d.pendingSkip += 8 * size
	d.mustSkip = true
}

// half returns the size of the first part of a cell.
//
// Parameters:
//   - size: the size of the cell.
func half(size int) int {
	if size > 2 {
		return (size + 2) >> 2 << 1
	}
	return 1
}

// readTree reads the part of the binary tree for a cell.
//
// Parameters:
//   - p: the plane.
//   - c: the cell.
//   - levels: the number of levels that the tree can have.
//   - strip: the width of a strip. The tree first divides the plane into strips.
func (d *indeo3) readTree(p *indeo3Plane, c cell, levels, strip int) error {
	if levels <= 0 {
		return picture.Invalid("number of levels")
	}
	for d.r.Left() >= 2 {
		switch d.readTreeCode() {
		case splitRows:
			first := c
			first.height = half(c.height)
			c.y += first.height
			c.height -= first.height
			if c.height <= 0 {
				return picture.Invalid("height of a cell")
			}
			if err := d.readTree(p, first, levels-1, strip); err != nil {
				return err
			}
		case splitColumns:
			first := c
			switch {
			case c.width > 2*strip:
				first.width = 2 * strip
			case c.width > strip:
				first.width = strip
			default:
				first.width = half(c.width)
			}
			c.x += first.width
			c.width -= first.width
			if c.width <= 0 {
				return picture.Invalid("width of a cell")
			}
			if err := d.readTree(p, first, levels-1, strip); err != nil {
				return err
			}
		case treeNull:
			if !c.isLeafTree {
				c.hasVector, c.isLeafTree = false, true
				continue
			}
			if d.readTreeCode() >= 2 {
				return picture.Invalid("code of an empty cell")
			}
			if !p.contains(&c) || !c.hasVector {
				return picture.Invalid("empty cell")
			}
			return d.copyCell(p, &c)
		case treeData:
			d.findData()
			if c.isLeafTree {
				if !p.contains(&c) {
					return picture.Invalid("position of a cell")
				}
				return d.readCell(p, &c)
			}
			if d.position >= len(d.data) || 2*int(d.data[d.position]) >= len(d.vectors) {
				return picture.Invalid("number of a motion vector")
			}
			vector := d.vectors[2*int(d.data[d.position]):]
			c.moveY, c.moveX = int(int8(vector[0])), int(int8(vector[1]))
			c.hasVector, c.isLeafTree = true, true
			d.skipData(1)
		}
	}
	return picture.Invalid("size of the tree")
}

// contains tells if a cell is in the plane.
//
// Parameters:
//   - c: the cell.
func (p *indeo3Plane) contains(c *cell) bool {
	return c.x+c.width <= p.width>>2 && c.y+c.height <= p.height>>2
}

// find returns the index of the first pixel of a cell in the buffer, and of the first pixel of its reference in the other buffer.
//
// Parameters:
//   - c: the cell.
func (p *indeo3Plane) find(c *cell) (current, reference int, err error) {
	x, y := 4*c.x+c.moveX, 4*c.y+c.moveY
	// A motion vector can also use the row above the picture.
	if y < -1 || x < 0 || y+4*c.height > p.height || x+4*c.width > p.width {
		return 0, 0, picture.Invalid("motion vector")
	}
	return (4*c.y+1)*p.stride + 4*c.x, (y+1)*p.stride + x, nil
}

// copyCell copies the reference of a cell.
//
// Parameters:
//   - p: the plane.
//   - c: the cell.
func (d *indeo3) copyCell(p *indeo3Plane, c *cell) error {
	to, from, err := p.find(c)
	if err != nil {
		return err
	}
	dst, src := p.buffers[d.current], p.buffers[d.current^1]
	for range 4 * c.height {
		copy(dst[to:to+4*c.width], src[from:])
		to, from = to+p.stride, from+p.stride
	}
	return nil
}
