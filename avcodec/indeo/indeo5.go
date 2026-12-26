// Indeo Video Interactive 5 decoder
// Copyright (c) 2009 Maxim Poliakovski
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

// Ported to Go from libavcodec/indeo5.c and libavcodec/indeo5data.h in FFmpeg 9.1.

package indeo

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// The types of a picture in Indeo 5.
const (
	intra5     = iota
	inter5     // A picture with a reference.
	scalable5  // A picture that only a scalable stream has. It is a reference only for the next picture of this type.
	droppable5 // A picture with a reference that is not a reference.
	null5      // There is no picture.
	invalid5
)

// sizes5 has the usual sizes of a picture divided by four. Number 15 shows that the size is in the header.
var sizes5 = [15][2]int{
	{160, 120}, {80, 60}, {40, 30}, {176, 120}, {88, 60}, {88, 72}, {44, 36}, {60, 45}, {160, 60}, {176, 60}, {20, 15}, {22, 18},
}

// lumaFormats5 has the transform and the sequence of the coefficients of each band with luma.
var lumaFormats5 = [4]bandFormat{
	{transform: slant2D8, isPredicted: true, scan: blocks.Zigzag[:]},
	{transform: slantRow8, scan: columns8x8},
	{transform: slantCol8, scan: rows8x8},
	{transform: noTransform, scan: rows8x8},
}

// chromaFormat5 has the transform and the sequence of the coefficients of chroma.
var chromaFormat5 = bandFormat{transform: slant2D4, isPredicted: true, scan: diagonal4x4}

// The flags in the header of a group of pictures.
const (
	hasGroupSize5    = 1 << 0
	isYUV420Planar5  = 1 << 1
	hasTransparency5 = 1 << 3
	isProtected5     = 1 << 5
	hasTiles5        = 1 << 6
)

// The flags in the header of a picture.
const (
	hasHeaderSize5  = 1 << 0
	hasQuantizers5  = 1 << 3
	hasChecksum5    = 1 << 4
	hasExtension5   = 1 << 5
	hasMacroblocks5 = 1 << 6 // The table with the codes for the macroblocks.
	hasBandSize5    = 1 << 7
)

// The flags in the header of a band.
const (
	isEmptyBand5         = 1 << 0
	inheritsMovement5    = 1 << 1
	hasBandQuantizers5   = 1 << 2
	inheritsQuantizer5   = 1 << 3
	hasCorrections5      = 1 << 4
	hasBandExtension5    = 1 << 5
	hasRunMap5           = 1 << 6
	hasBlocks5           = 1 << 7 // The table with the codes for the blocks.
	continuedExtension16 = 0x8000
)

// indeo5 decodes Indeo 5.
type indeo5 struct {
	interactive
	isWaiting   bool   // The decoder needs a picture with a correct header of a group.
	groupFlags  uint32 // The flags of the last group.
	flags       uint32 // The flags of the picture.
	buffer      int    // The number of the buffer for the next picture that is a reference.
	extra       int    // The number of the buffer that a sequence of scalable pictures uses in turn with the current one.
	hasSequence bool   // There is a sequence of scalable pictures.
}

// openIndeo5 makes the decoder of a stream.
//
// Parameters:
//   - stream: the format of the stream.
func openIndeo5(stream *avcodec.Parameters, _ *avutil.Options) (picture.Reader, error) {
	d := &indeo5{isWaiting: true}
	d.interactive = interactive{Base: picture.NewBase(stream), variant: d}
	d.macroblocks.defaults = &defaultCodes().macroblocks
	d.Stream.PixelFormat = avutil.PixelFormatYUV410P
	width, height := stream.Width, stream.Height
	d.layout = layout{width: width, height: height, tileWidth: width, tileHeight: height, lumaBands: 1, chromaBands: 1}
	return d, d.allocate(d.layout)
}

// ReadPicture implements [picture.Reader].
func (d *indeo5) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	d.r = bitio.NewLittleReader(packet.Data)
	if err := d.readHeader(); err != nil {
		return nil, err
	}
	if d.isWaiting {
		return nil, picture.Invalid("sequence of the pictures")
	}
	if d.groupFlags&isProtected5 != 0 {
		return nil, picture.Unsupported("file with a password")
	}
	return d.readPicture()
}

// readHeader implements [variant].
func (d *indeo5) readHeader() error {
	const startCode = 0x1f
	r := &d.r
	if r.Bits(5) != startCode {
		return picture.Invalid("start code")
	}
	d.previousKind, d.kind = d.kind, int(r.Bits(3))
	if d.kind >= invalid5 {
		d.kind = intra5
		return picture.Invalid("type of the picture")
	}
	r.Skip(8) // The number of the picture.
	if d.kind == intra5 {
		err := d.readGroup()
		if d.isWaiting = err != nil; d.isWaiting {
			return err
		}
	}
	if d.kind == scalable5 && !d.layout.isScalable() {
		d.kind = inter5
		return picture.Invalid("type of the picture")
	}
	d.isIntra, d.hasOnlyIntra = d.kind == intra5, d.kind == intra5
	if d.kind != null5 {
		d.flags = r.Bits(8)
		d.hasQuantizers = d.flags&hasQuantizers5 != 0
		if d.flags&hasHeaderSize5 != 0 {
			r.Skip(24)
		}
		if d.flags&hasChecksum5 != 0 {
			r.Skip(16)
		}
		if d.flags&hasExtension5 != 0 {
			d.skipExtension()
		}
		if err := d.macroblocks.read(r, d.flags&hasMacroblocks5 != 0); err != nil {
			return err
		}
		r.Skip(3)
	}
	r.Align()
	return nil
}

// skipExtension goes to the end of an extension of a header.
func (d *indeo5) skipExtension() {
	for {
		size := 8 * int(d.r.Bits(8))
		if size == 0 || size > d.r.Left() {
			return
		}
		d.r.Skip(size)
	}
}

// readGroup reads the header of a group of pictures.
func (d *indeo5) readGroup() error {
	r := &d.r
	d.groupFlags = r.Bits(8)
	if d.groupFlags&hasGroupSize5 != 0 {
		r.Skip(16)
	}
	if d.groupFlags&isProtected5 != 0 {
		r.Skip(32)
	}
	l, err := d.readLayout()
	if err != nil {
		return err
	}
	if l != d.layout || d.isWaiting {
		if err := d.allocate(l); err != nil {
			return err
		}
		d.layout = l
	}
	needsTiles := false
	for i := range d.planes[:2] {
		for j := range d.planes[i].bands {
			b := &d.planes[i].bands[j]
			macroblockSize, blockSize := b.macroblockSize, b.blockSize
			if err := d.readFormat(b); err != nil {
				return err
			}
			// Only the last band has an effect. This is the same as in the original decoder.
			needsTiles = macroblockSize != b.macroblockSize || blockSize != b.blockSize
		}
	}
	for i := range d.planes[2].bands {
		d.planes[2].bands[i].bandFormat = d.planes[1].bands[i].bandFormat
	}
	if needsTiles {
		if err := d.divide(); err != nil {
			return err
		}
	}
	if d.groupFlags&hasTransparency5 != 0 {
		if r.Bits(3) != 0 {
			return picture.Invalid("header of a group")
		}
		if r.Flag() {
			r.Skip(24) // The color of a transparent pixel.
		}
	}
	r.Align()
	r.Skip(23)
	if r.Flag() {
		for r.Bits(16)&continuedExtension16 != 0 {
		}
	}
	r.Align()
	return nil
}

// readLayout reads the sizes in the header of a group.
func (d *indeo5) readLayout() (l layout, err error) {
	const largestTile = 256
	r := &d.r
	tileSize := 0
	if d.groupFlags&hasTiles5 != 0 {
		tileSize = 64 << r.Bits(2)
	}
	if tileSize > largestTile {
		return l, picture.Invalid("size of a tile")
	}
	l.lumaBands, l.chromaBands = int(r.Bits(2))*3+1, int(r.Bits(1))*3+1
	if err := l.checkBands(); err != nil {
		return l, err
	}
	if i := int(r.Bits(4)); i < len(sizes5) {
		l.width, l.height = sizes5[i][0]*4, sizes5[i][1]*4
	} else {
		l.height, l.width = int(r.Bits(13)), int(r.Bits(13))
	}
	if d.groupFlags&isYUV420Planar5 != 0 {
		return l, picture.Unsupported("format of the pixels")
	}
	l.tileWidth, l.tileHeight = l.width, l.height
	if tileSize > 0 {
		l.tileWidth, l.tileHeight = tileSize, tileSize
	}
	return l, nil
}

// readFormat reads the sizes of a band and selects its transform.
//
// Parameters:
//   - b: the band.
func (d *indeo5) readFormat(b *band) error {
	r := &d.r
	half := int(r.Bits(1))
	hasOneBlock := r.Flag()
	b.blockSize = 8 >> r.Bits(1)
	b.macroblockSize = b.blockSize
	if !hasOneBlock {
		b.macroblockSize *= 2
	}
	if r.Flag() {
		return picture.Unsupported("transform")
	}
	format, quantizer := chromaFormat5, len(quantizers5)-1
	if b.plane == 0 {
		format, quantizer = lumaFormats5[b.number], 0
		if d.layout.isScalable() {
			quantizer = b.number + 1
		}
	}
	format.macroblockSize, format.blockSize, format.half = b.macroblockSize, b.blockSize, half
	format.quantizers = quantizers5[quantizer]
	b.bandFormat = format
	if b.transform.size != b.blockSize {
		return picture.Invalid("size of the blocks")
	}
	if r.Bits(2) != 0 {
		return picture.Invalid("end of the format of a band")
	}
	return nil
}

// readBandHeader implements [variant].
func (d *indeo5) readBandHeader(b *band) (err error) {
	r := &d.r
	flags := r.Bits(8)
	if flags&isEmptyBand5 != 0 {
		// A band stays empty until the size of the picture changes. This is the same as in the original decoder.
		b.isEmpty = true
		return nil
	}
	if d.flags&hasBandSize5 != 0 {
		r.Skip(24)
	}
	b.inheritsMovement = flags&inheritsMovement5 != 0
	b.hasQuantizers = flags&hasBandQuantizers5 != 0
	b.inheritsQuantizer = flags&inheritsQuantizer5 != 0 || !b.hasQuantizers
	b.corrections = nil
	if flags&hasCorrections5 != 0 {
		if b.corrections, err = d.readCorrections(); err != nil {
			return err
		}
	}
	b.runs = d.readRunMap(flags&hasRunMap5 != 0)
	if err := b.codes.read(r, flags&hasBlocks5 != 0); err != nil {
		return err
	}
	if r.Flag() {
		r.Skip(16) // The checksum.
	}
	b.quantizer = int(r.Bits(5))
	if flags&hasBandExtension5 != 0 {
		r.Align()
		d.skipExtension()
	}
	r.Align()
	return nil
}

// switchBuffers implements [variant].
func (d *indeo5) switchBuffers() {
	switch d.previousKind {
	case intra5, inter5:
		d.buffer ^= 1
		d.current, d.reference = d.buffer, d.buffer^1
	case scalable5:
		if !d.hasSequence {
			d.extra, d.hasSequence = extraBuffer, true
		}
		d.current, d.extra = d.extra, d.current
		d.reference = d.extra
	}
	if d.kind == intra5 {
		d.buffer = 0
	}
	if d.kind == intra5 || d.kind == inter5 {
		d.hasSequence = false
		d.current, d.reference = d.buffer, d.buffer^1
	}
}

// isNull implements [variant].
func (d *indeo5) isNull() bool { return d.kind == null5 }

// join implements [variant].
func (d *indeo5) join(f *avutil.Frame, p *plane) { d.joiner.join53(f, p) }
