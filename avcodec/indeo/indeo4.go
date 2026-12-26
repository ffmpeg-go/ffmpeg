// Indeo Video Interactive 4 decoder
// Copyright (c) 2009-2011 Maxim Poliakovski
// Copyright (c) 2009-2010 Maxim Poliakovski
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

// Ported to Go from libavcodec/indeo4.c and libavcodec/indeo4data.h in FFmpeg 9.1.

package indeo

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// The types of a picture in Indeo 4.
const (
	intra4         = iota
	intraSpecial4  // A picture that has only macroblocks without a reference, but it can have empty macroblocks.
	inter4         // A picture with one reference.
	bidirectional4 // A picture with two references.
	droppable4     // A picture with one reference that is not a reference.
	nullFirst4     // There is no picture.
	nullLast4      // There is no picture, but the decoder must show the picture that was in the same packet as the last one.
	invalid4
)

// sizes4 has the usual sizes of a picture. The next number shows that the size is in the header.
var sizes4 = [7][2]int{{640, 480}, {320, 240}, {160, 120}, {704, 480}, {352, 240}, {352, 288}, {176, 144}}

// transform4 is a transform for the headers of Indeo 4.
type transform4 struct {
	*transform
	isPredicted bool
}

// transforms4 has the transforms by the number in the header. The other numbers are for the cosine transform, which no known file
// uses.
var transforms4 = [18]transform4{
	{haar2D8, true}, {haarRow8, false}, {haarColumn8, false}, {noTransform, true}, {slant2D8, true}, {slantRow8, true},
	{slantCol8, true}, {}, {}, {}, {haar2D4, true}, {slant2D4, true}, {}, {haarRow4, false}, {haarColumn4, false},
	{slantRow4, false}, {slantCol4, false}, {},
}

// The sequences of the coefficients.
var (
	rows8x8      = sequence(8, false)
	columns8x8   = sequence(8, true)
	rows4x4      = sequence(4, false)
	columns4x4   = sequence(4, true)
	diagonal4x4  = []uint8{0, 1, 4, 8, 5, 2, 3, 6, 9, 12, 13, 10, 7, 11, 14, 15}
	alternate4x4 = []uint8{0, 1, 4, 5, 8, 12, 2, 3, 9, 13, 6, 7, 10, 11, 14, 15}
	alternate8x8 = []uint8{
		0, 8, 1, 9, 16, 24, 2, 3, 17, 25, 10, 11, 32, 40, 48, 56,
		4, 5, 6, 7, 33, 41, 49, 57, 18, 19, 26, 27, 12, 13, 14, 15,
		34, 35, 43, 42, 50, 51, 59, 58, 20, 21, 22, 23, 31, 30, 29, 28,
		36, 37, 38, 39, 47, 46, 45, 44, 52, 53, 54, 55, 63, 62, 61, 60,
	}
	// scans4 has the sequences by the number in the header.
	scans4 = [15][]uint8{
		blocks.Zigzag[:], alternate8x8, rows8x8, columns8x8, blocks.Zigzag[:],
		diagonal4x4, alternate4x4, columns4x4, rows4x4, diagonal4x4,
		rows8x8, rows8x8, rows8x8, rows8x8, rows8x8,
	}
	// matrices4 has the number of the matrix by the number in the header. The first 15 are for blocks with 8 rows and columns.
	matrices4 = [22]uint8{0, 1, 0, 2, 1, 3, 0, 4, 1, 5, 0, 1, 6, 7, 8, 0, 1, 2, 2, 3, 3, 4}
)

// sequence returns the positions of the coefficients one row, or one column, after the other.
//
// Parameters:
//   - size: the number of rows and columns.
//   - isColumns: true if the first step is down.
func sequence(size int, isColumns bool) []uint8 {
	positions := make([]uint8, size*size)
	for i := range positions {
		if positions[i] = uint8(i); isColumns {
			positions[i] = uint8(i%size*size + i/size)
		}
	}
	return positions
}

// indeo4 decodes Indeo 4.
type indeo4 struct {
	interactive
	blocks codeTable // The codes for the bands without a table.
	// next is the picture that was in the same packet as the last picture without a reference. The encoder does this if the
	// stream has bidirectional pictures.
	next *avutil.Frame
}

// openIndeo4 makes the decoder of a stream.
//
// Parameters:
//   - stream: the format of the stream.
func openIndeo4(stream *avcodec.Parameters, _ *avutil.Options) (picture.Reader, error) {
	d := &indeo4{}
	d.interactive = interactive{Base: picture.NewBase(stream), variant: d, isFour: true, reference: 1, second: 3}
	d.macroblocks.defaults, d.blocks.defaults = &defaultCodes().macroblocks, &defaultCodes().blocks
	d.Stream.PixelFormat = avutil.PixelFormatYUV410P
	return d, nil
}

// ReadPicture implements [picture.Reader].
func (d *indeo4) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	d.r = bitio.NewLittleReader(packet.Data)
	if err := d.readHeader(); err != nil {
		return nil, err
	}
	if d.kind == nullLast4 {
		f := d.next
		d.next = nil
		return f, nil
	}
	f, err := d.readPicture()
	if err != nil || f == nil || d.kind != intra4 {
		return f, err
	}
	if err := d.readNext(packet.Data); err != nil {
		f.Release()
		return nil, err
	}
	return f, nil
}

// readNext reads the picture that can be after a picture without a reference.
//
// Parameters:
//   - data: the data of the packet.
func (d *indeo4) readNext(data []byte) error {
	const (
		startSize = 21
		start     = startCode4 | inter4<<18
	)
	// A text with the version of the encoder ends with a zero.
	for d.r.Bits(8) != 0 {
		if d.r.Left() < 8 {
			return picture.Invalid("size of the packet")
		}
	}
	d.r.Skip(64 - d.r.Position()&0x18)
	if d.r.Left() <= startSize-3 || d.r.Peek(startSize) != start {
		return nil
	}
	d.Close()
	d.r = bitio.NewLittleReader(data[d.r.Position()>>3:])
	// The first picture is correct, and thus an error in the second one has no effect on it.
	if d.readHeader() == nil {
		d.next, _ = d.readPicture()
	}
	return nil
}

// Close releases the picture that the decoder did not show.
func (d *indeo4) Close() {
	if d.next != nil {
		d.next.Release()
		d.next = nil
	}
}

// startCode4 is the start of a picture. It has 18 bits.
const startCode4 = 0x3fff8

// readHeader implements [variant].
func (d *indeo4) readHeader() error {
	r := &d.r
	if r.Bits(18) != startCode4 {
		return picture.Invalid("start code")
	}
	d.previousKind, d.kind = d.kind, int(r.Bits(3))
	if d.kind == invalid4 {
		return picture.Invalid("type of the picture")
	}
	d.isIntra, d.hasOnlyIntra, d.isBidirectional = d.kind == intra4, d.kind <= intraSpecial4, d.kind == bidirectional4
	r.Skip(1) // The transparency.
	if r.Flag() {
		return picture.Invalid("header")
	}
	if r.Flag() {
		r.Skip(24) // The size of the data.
	}
	if d.kind >= nullFirst4 {
		return nil
	}
	if r.Flag() {
		r.Skip(32) // The key of a protected file. The data is not encrypted.
	}
	if err := d.readLayout(); err != nil {
		return err
	}
	if r.Flag() {
		r.Skip(20) // The number of the picture.
	}
	if r.Flag() {
		r.Skip(8) // The estimated time for the decoder.
	}
	if err := d.macroblocks.read(r, r.Flag()); err != nil {
		return err
	}
	if err := d.blocks.read(r, r.Flag()); err != nil {
		return err
	}
	if r.Flag() {
		r.Skip(3) // The number of a run map. The bands have their own numbers.
	}
	r.Skip(1)
	d.hasQuantizers = r.Flag()
	r.Skip(5) // The quantizer. The bands have their own ones.
	if r.Flag() {
		r.Skip(3)
	}
	if r.Flag() {
		r.Skip(16) // The checksum.
	}
	for r.Flag() {
		if r.Left() < 10 {
			return picture.Invalid("size of the packet")
		}
		r.Skip(8) // An extension of the header.
	}
	r.Skip(1)
	r.Align()
	return nil
}

// readLayout reads the sizes in the header of a picture.
func (d *indeo4) readLayout() (err error) {
	r := &d.r
	var l layout
	if i := int(r.Bits(3)); i < len(sizes4) {
		l.width, l.height = sizes4[i][0], sizes4[i][1]
	} else {
		l.height, l.width = int(r.Bits(16)), int(r.Bits(16))
	}
	l.tileWidth, l.tileHeight = l.width, l.height
	if r.Flag() {
		const fullSize = 15
		for _, size := range [2]*int{&l.tileHeight, &l.tileWidth} {
			if n := int(r.Bits(4)); n != fullSize {
				*size = (n + 1) << 5
			}
		}
	}
	if r.Bits(2) != 0 {
		return picture.Unsupported("format of the pixels")
	}
	if l.lumaBands = d.readBandCount(); l.lumaBands > 0 {
		l.chromaBands = d.readBandCount()
	}
	if err := avutil.CheckImageSize(l.width, l.height); err != nil {
		return err
	}
	if err := l.checkBands(); err != nil || l == d.layout {
		return err
	}
	if err := d.allocate(l); err != nil {
		d.layout.lumaBands = 0
		return err
	}
	d.layout = l
	for i := range d.planes {
		for j := range d.planes[i].bands {
			b := &d.planes[i].bands[j]
			switch {
			case i > 0:
				b.macroblockSize, b.blockSize = 4, 4
			case l.isScalable():
				b.macroblockSize, b.blockSize = 8, 8
			default:
				b.macroblockSize, b.blockSize = 16, 8
			}
		}
	}
	return d.divide()
}

// readBandCount reads the structure of a plane. It returns the number of bands, or zero if the structure is not correct.
func (d *indeo4) readBandCount() int {
	const (
		divided = 2
		oneBand = 3
	)
	switch d.r.Bits(2) {
	case oneBand:
		return 1
	case divided:
		for range 4 {
			if d.r.Bits(2) != oneBand {
				return 0
			}
		}
		return 4
	}
	return 0
}

// readBandHeader implements [variant]. The band changes only if the header is correct.
func (d *indeo4) readBandHeader(target *band) error {
	r, changed := &d.r, *target
	b := &changed
	if int(r.Bits(2)) != b.plane || int(r.Bits(4)) != b.number {
		return picture.Invalid("sequence of the bands")
	}
	if b.isEmpty = r.Flag(); !b.isEmpty {
		if r.Flag() {
			r.Skip(16) // The size of the header.
		}
		if b.half = int(r.Bits(2)); b.half > 1 {
			return picture.Unsupported("unit of the motion vectors")
		}
		if r.Flag() {
			r.Skip(16) // The checksum.
		}
		if err := d.readFormat(b); err != nil {
			return err
		}
		var err error
		if r.Flag() {
			err = b.codes.read(r, true)
		} else {
			b.codes.VLC = d.blocks.VLC
		}
		if err != nil {
			return err
		}
		b.runs = d.readRunMap(r.Flag())
		b.corrections = nil
		if r.Flag() {
			if b.corrections, err = d.readCorrections(); err != nil {
				return err
			}
		}
	}
	r.Align()
	if b.scan == nil {
		return picture.Invalid("header of a band")
	}
	*target = changed
	return nil
}

// readFormat reads the sizes, the transform and the matrix of a band.
//
// Parameters:
//   - b: the band.
func (d *indeo4) readFormat(b *band) error {
	r := &d.r
	size := r.Bits(2)
	if size == 3 {
		return picture.Invalid("size of the blocks")
	}
	previousSize := b.blockSize
	b.macroblockSize, b.blockSize = 16>>size, 8>>(size>>1)
	b.inheritsMovement, b.inheritsQuantizer = r.Flag(), r.Flag()
	b.quantizer = int(r.Bits(5))
	if isSame := r.Flag(); isSame && d.kind != intra4 {
		if previousSize != b.blockSize || len(b.scan) != b.blockSize*b.blockSize {
			return picture.Invalid("size of the blocks")
		}
		return nil
	}
	number := r.Bits(5)
	if int(number) >= len(transforms4) || transforms4[number].transform == nil {
		return picture.Unsupported("transform")
	}
	b.transform, b.isPredicted = transforms4[number].transform, transforms4[number].isPredicted
	scan := int(r.Bits(4))
	if b.transform.size != b.blockSize || scan >= len(scans4) || len(scans4[scan]) != b.blockSize*b.blockSize {
		return picture.Invalid("transform")
	}
	b.scan = scans4[scan]
	matrix := int(r.Bits(5))
	if matrix >= len(matrices4) {
		return picture.Invalid("number of a matrix")
	}
	matrix = int(matrices4[matrix])
	switch {
	case b.blockSize == 8:
		b.quantizers = matrixSet{intra: intra8x8[matrix], inter: inter8x8[matrix]}
	case matrix < len(intra4x4):
		b.quantizers = matrixSet{intra: intra4x4[matrix], inter: inter4x4[matrix]}
	default:
		return picture.Invalid("number of a matrix")
	}
	return nil
}

// switchBuffers implements [variant].
func (d *indeo4) switchBuffers() {
	if d.previousKind > inter4 {
		return
	}
	if d.kind > inter4 {
		d.reference, d.second = d.second, d.reference
	}
	d.current, d.reference = d.reference, d.current
}

// isNull implements [variant].
func (d *indeo4) isNull() bool { return d.kind >= nullFirst4 }

// join implements [variant].
func (d *indeo4) join(f *avutil.Frame, p *plane) { joinHaar(f, p) }
