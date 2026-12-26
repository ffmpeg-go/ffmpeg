// Frames of VP3, VP4 and Theora
// Copyright (C) 2003-2004 The FFmpeg project
// Copyright (C) 2019 Peter Ross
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

// Ported to Go from libavcodec/vp3.c in FFmpeg 9.1.

package vp3

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avcodec/xiph"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	register("vp3", "On2 VP3", (*decoder).startVP3)
	register("vp4", "On2 VP4", (*decoder).startVP3)
	register(string(avcodec.Theora), "Theora", (*decoder).startTheora)
}

// register adds the decoder for one of the formats.
//
// Parameters:
//   - name, longName: the names of the decoder.
//   - start: reads the properties of the stream.
func register(name, longName string, start func(d *decoder) error) {
	picture.Register(avcodec.Descriptor{Name: name, LongName: longName},
		func(stream *avcodec.Parameters, _ *avutil.Options) (picture.Reader, error) {
			d := &decoder{Base: picture.NewBase(stream)}
			d.Stream.Color.Location = avutil.ChromaCenter
			return d, start(d)
		})
}

// firstVP4 is the first version with the syntax of VP4.
const firstVP4 = 2

// These are the types of a macroblock and its blocks.
const (
	kindStill = iota // The block is equal to that in the previous frame, and differences follow.
	kindInside
	kindDelta
	kindLast       // The vector is the last one.
	kindSecondLast // The vector is the one before the last one.
	kindGoldenStill
	kindGoldenDelta
	kindFour // Each block of luma has a vector.
	kindCopy // The block is not in the packet.
)

// vector is the movement of a block. The unit is half a pixel of luma.
type vector struct{ x, y int8 }

// plane has the size of one plane.
type plane struct {
	width, height  int // The size in pixels.
	columns, rows  int // The size in blocks.
	shiftX, shiftY int // The differences to the size of the luma.
	first          int // The index of the first block in the lists of the decoder.
}

// size returns the number of squares with a given size that a plane needs.
//
// Parameters:
//   - side: the number of pixels in a row of the square.
func (p *plane) size(side int) (columns, rows int) {
	return (p.width + side - 1) / side, (p.height + side - 1) / side
}

// decoder makes pictures from the packets of a stream.
type decoder struct {
	picture.Base
	theora    int // The version of Theora, or zero for VP3 and VP4.
	version   int // The version of VP3 and VP4. It is 1 for Theora.
	isFlipped bool
	left, top int // The position of the visible part.
	settings  settings

	planes      [3]plane
	superblocks []uint8 // Refer to readBlocks and readPatterns.
	macroblocks []uint8 // The type of each macroblock.
	order       []int32 // The index of each block in the sequence of the packets, or -1 for blocks outside of the frame.
	inside      []int32 // The same without the blocks outside.
	starts      [4]int  // The position of each plane in the field inside.

	isKey          bool
	quantizers     [3]int // The indexes of the factors in the settings, or -1.
	quantizerCount int
	factors        [3][2][3][64]int16 // The indexes are the quantizer, the use of a reference, and the plane.
	limit          int32              // The limit of the edge filter.

	// Each of these lists has one element for each block, first those of the luma.
	kinds   []uint8
	means   []int16 // The first coefficients.
	choices []uint8 // The indexes in the field quantizers.
	vectors [2][]vector

	coded     [3][]int32 // The indexes of the blocks that are in the packet.
	codedList []int32    // The memory for coded. It has the blocks of all planes.
	tokens    []int16    // Refer to tokenReader.
	next      [3][64]int // The position in the field tokens for each plane and coefficient.
	isRead    []bool     // For VP4, the blocks for which the decoder already has the first coefficient.

	golden, previous *avutil.Frame
}

// startVP3 prepares the decoder for a stream of VP3 or VP4.
func (d *decoder) startVP3() error {
	d.isFlipped = true
	switch d.Tag() {
	case "VP40":
		d.version = 3
	case "VP30":
		d.version = 0
	default:
		d.version = 1
	}
	d.Stream.PixelFormat = avutil.PixelFormatYUV420P
	if d.version >= firstVP4 {
		d.settings = settings4()
	} else {
		d.settings = settings3()
	}
	return d.resize(d.Stream.Width, d.Stream.Height)
}

// startTheora prepares the decoder with the headers of a stream.
func (d *decoder) startTheora() error {
	headers, err := xiph.Split(d.Stream.Extradata, TheoraHeaderSize)
	if err != nil {
		return err
	}
	if err := d.readHeader(headers[0]); err != nil || d.theora < alpha3 {
		return err
	}
	return d.readSettings(headers[2])
}

// readHeader starts the decoder again with the first header of a Theora stream.
//
// Parameters:
//   - header: the header.
func (d *decoder) readHeader(header []byte) error {
	d.kinds, d.theora = nil, 0
	h, err := ReadTheoraHeader(header)
	if err != nil {
		return err
	}
	d.version, d.theora = 1, max(h.Version, 1)
	d.isFlipped = d.theora >= alpha3
	d.settings = settings3()
	h.apply(&d.Stream)
	if err := d.resize(h.CodedWidth, h.CodedHeight); err != nil {
		return err
	}
	d.left, d.top = h.Left, h.CodedHeight-h.Height-h.Below
	return nil
}

// readSettings starts the decoder again with the tables in the third header of a Theora stream.
//
// Parameters:
//   - header: the header.
func (d *decoder) readSettings(header []byte) error {
	if d.kinds == nil {
		return picture.Invalid("sequence of the headers")
	}
	settings, err := readTheoraSettings(header, d.theora)
	if err != nil {
		d.kinds = nil
		return err
	}
	d.settings = settings
	return d.resize(d.planes[0].width, d.planes[0].height)
}

// resize removes all frames and prepares the lists for a size.
//
// Parameters:
//   - width, height: the size of the picture. The frames are larger if it is not a multiple of 16.
func (d *decoder) resize(width, height int) error {
	d.Close()
	d.kinds = nil
	if err := avutil.CheckImageSize(width, height); err != nil {
		return err
	}
	width, height = (width+15)&^15, (height+15)&^15
	if width < 18 {
		return picture.Unsupported("width")
	}
	d.quantizers = [3]int{-1, -1, -1}
	format := d.Stream.PixelFormat.Descriptor()
	d.order, d.inside = nil, nil
	blocks, macroblocks := 0, 0
	for i := range d.planes {
		p := &d.planes[i]
		*p = plane{width: width, height: height, first: blocks}
		if i > 0 {
			p.shiftX, p.shiftY = format.ChromaShiftX, format.ChromaShiftY
			p.width, p.height = width>>p.shiftX, height>>p.shiftY
		}
		p.columns, p.rows = p.size(8)
		blocks += p.columns * p.rows
		columns, rows := p.size(16)
		macroblocks += columns * rows
		d.addBlocks(p)
		d.starts[i+1] = len(d.inside)
	}
	d.superblocks = make([]uint8, max(len(d.order)/16, macroblocks))
	columns, rows := d.planes[0].size(16)
	d.macroblocks = make([]uint8, columns*rows)
	d.kinds, d.means, d.choices = make([]uint8, blocks), make([]int16, blocks), make([]uint8, blocks)
	for i := range d.vectors {
		d.vectors[i] = make([]vector, d.planes[i].columns*d.planes[i].rows)
	}
	d.codedList = make([]int32, 0, blocks)
	d.isRead = make([]bool, blocks)
	d.tokens = make([]int16, 65*blocks) // A frame uses fewer tokens, but after an error the decoder can read some more.
	return nil
}

// addBlocks puts the blocks of a plane in the sequence of the packets.
//
// Parameters:
//   - p: the plane.
func (d *decoder) addBlocks(p *plane) {
	columns, rows := p.size(32)
	for i := range columns * rows {
		for _, position := range hilbert {
			x, y := i%columns*4+position[0], i/columns*4+position[1]
			index := int32(-1)
			if x < p.columns && y < p.rows {
				index = int32(p.first + y*p.columns + x)
				d.inside = append(d.inside, index)
			}
			d.order = append(d.order, index)
		}
	}
}

// Close implements [avcodec.Closer].
func (d *decoder) Close() {
	d.keep(&d.golden, nil)
	d.keep(&d.previous, nil)
}

// keep changes a reference.
//
// Parameters:
//   - reference: the reference.
//   - f: the new frame, or nil.
func (d *decoder) keep(reference **avutil.Frame, f *avutil.Frame) {
	if *reference != nil {
		(*reference).Release()
	}
	if *reference = nil; f != nil {
		*reference = f.Share()
	}
}

// ReadPicture implements [picture.Reader].
func (d *decoder) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	r := bitio.NewReader(packet.Data)
	if d.theora != 0 && r.Flag() {
		switch r.Bits(7) {
		case 0:
			return nil, d.readHeader(packet.Data)
		case 2:
			return nil, d.readSettings(packet.Data)
		}
		return nil, picture.Invalid("type of the packet")
	}
	if d.kinds == nil {
		return nil, picture.Invalid("sequence of the headers")
	}
	d.isKey = !r.Flag()
	d.readQuantizers(&r)
	f, err := d.NewBlockFrame(d.planes[0].width, d.planes[0].height)
	if err != nil {
		return nil, err
	}
	defer f.Release()
	if d.isKey {
		d.readKeyHeader(&r)
	} else if d.golden == nil {
		// The first frame is not a key frame. All bytes of its references are then zero.
		empty, err := d.NewBlockFrame(d.planes[0].width, d.planes[0].height)
		if err != nil {
			return nil, err
		}
		d.golden, d.previous = empty, empty.Share()
	}
	if err := d.readFrame(&r); err != nil {
		return nil, err
	}
	for plane := range d.planes {
		d.paintPlane(f, plane)
	}
	d.keep(&d.previous, f)
	if d.isKey {
		d.keep(&d.golden, f)
	}
	f.Key, f.Picture = d.isKey, avutil.PictureP
	if d.isKey {
		f.Picture = avutil.PictureI
	}
	if d.isFlipped {
		return d.NewFlipped(f, d.left, d.top)
	}
	out := f.Share()
	out.Width, out.Height = d.Stream.Width, d.Stream.Height
	return out, nil
}

// readQuantizers reads the quantizers of a frame, and calculates the factors that change.
//
// Parameters:
//   - r: the packet.
func (d *decoder) readQuantizers(r *bitio.Reader) {
	if d.theora == 0 {
		r.Skip(1)
	}
	last := d.quantizers
	d.quantizers = [3]int{-1, -1, -1}
	d.quantizerCount = 0
	for isLast := false; !isLast; {
		d.quantizers[d.quantizerCount] = int(r.Bits(6))
		d.quantizerCount++
		isLast = d.theora < alpha3 || d.quantizerCount == len(d.quantizers) || !r.Flag()
	}
	d.limit = int32(d.settings.limits[d.quantizers[0]])
	for i, quantizer := range d.quantizers[:d.quantizerCount] {
		// The first coefficients of all blocks use the first quantizer.
		if quantizer != last[i] || d.quantizers[0] != last[0] {
			for hasReference := range d.factors[i] {
				for p := range d.factors[i][hasReference] {
					factors := &d.factors[i][hasReference][p]
					d.settings.calculate(factors, quantizer, hasReference, p, d.version)
					factors[0] = d.factors[0][hasReference][p][0]
				}
			}
		}
	}
}

// readKeyHeader reads the part of the header that only a key frame has.
//
// Parameters:
//   - r: the packet.
func (d *decoder) readKeyHeader(r *bitio.Reader) {
	if d.theora == 0 {
		r.Skip(4 + 4) // The codes of the width and the height.
		if d.version != 0 {
			d.version = int(r.Bits(5))
		}
	}
	if d.version != 0 || d.theora != 0 {
		r.Skip(1 + 2) // The type of the key frame, and bits without a function.
		if d.version >= firstVP4 {
			r.Skip(8 + 8 + 8 + 8 + 2) // The size in macroblocks, and a scale for the display.
		}
	}
}

// readFrame reads the contents of a frame.
//
// Parameters:
//   - r: the packet, after the header.
func (d *decoder) readFrame(r *bitio.Reader) error {
	clear(d.kinds)
	clear(d.means)
	clear(d.choices)
	readBlocks, readTokens := (*decoder).readBlocks, (*decoder).readTokens
	if d.version >= firstVP4 {
		readBlocks, readTokens = (*decoder).readPatterns, (*decoder).readTokens4
	}
	if err := readBlocks(d, r); err != nil {
		return err
	}
	if err := d.readKinds(r); err != nil {
		return err
	}
	if err := d.readVectors(r); err != nil {
		return err
	}
	if err := d.readChoices(r); err != nil {
		return err
	}
	return readTokens(d, r)
}
