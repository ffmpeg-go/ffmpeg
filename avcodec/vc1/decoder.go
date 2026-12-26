// VC-1 and Windows Media Video 9 decoder
// Copyright (c) 2011 Mashiat Sarker Shakkhar
// Copyright (c) 2006-2007 Konstantin Shishkov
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

// Ported to Go from libavcodec/vc1dec.c in FFmpeg 9.1.

// Package vc1 decodes VC-1 and Windows Media Video 9.
//
// A stream of the simple or main profile has one header in the file, and a packet is one picture. A stream of the advanced profile
// has start codes. A picture can then have slices, and two fields as separate pictures.
package vc1

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/conceal"
	"github.com/avsuite-go/ffmpeg/avcodec/intrax8"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are the errors for packets.
var (
	errSize   = picture.Invalid("size")
	errFields = picture.Invalid("fields")
	errData   = picture.Invalid("macroblocks")
)

// decoder decodes all profiles.
type decoder struct {
	picture.Base
	header
	layout
	macroblock
	r     coefficientReader
	times avcodec.TimeGuesser

	hasUnits   bool // The packets have start codes.
	lowDelay   bool // There are no B-pictures.
	sprites    *sprites
	lastPacket avcodec.Packet
	data       []byte // The data of the packet without the bytes that prevent false start codes.

	current, previous, next *shown
	unused                  []*shown // Pictures with memory for tables of the correct size.
	references              [referenceCount]reference
	targets                 [3]target
	status                  conceal.Status

	// These are the properties of the present slice. The offsets are not zero for the second field. They select its part of the
	// tables that have the data of the two fields.
	startRow, endRow int
	halfLuma         int
	halfChroma       int
	halfMacroblocks  int
	intraKind        intraKind
	intraTable       *coefficientTable // The codes for the luma of intra blocks.
	interTable       *coefficientTable // The codes for all other blocks.
	interOrders      [shapeCount][]uint8
	writesUnsigned   bool // The intra blocks have the range of pixels.
	scan             *scanTables
	transforms       transforms
	x8               *intrax8.Decoder
	difference       blocks.Block
	spare            []byte // The memory for blocks at the border.
	buffer           []byte // The memory for a prediction before an average.
	coefficients     [2][]coefficients

	// These tables have an element for each block. Refer to [layout].
	means                  []int16
	edges                  []edgeValues
	isIntraBlock           []bool
	isCodedBlock           []bool
	hasFieldVector         []bool    // The block is in a macroblock with separate vectors for the fields.
	opposite, nextOpposite [2][]bool // The vectors that point to the field with the other rows, also for the next picture.

	// These tables have an element for each macroblock.
	quantizers  []int8
	information []information
}

// open makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
//   - hasUnits: true for VC-1, and false for Windows Media Video 9.
//   - isImage: true for the decoders that move and mix pictures.
func open(stream *avcodec.Parameters, hasUnits, isImage bool) (avcodec.Decoder, error) {
	const leastUnits = 16
	d := &decoder{Base: picture.NewBase(stream), hasUnits: hasUnits}
	d.header.sequence.stream, d.codes, d.brightness = &d.Stream, newCodeTables(), newBrightness()
	width, height := stream.Width, stream.Height
	if hasUnits {
		if len(stream.Extradata) < leastUnits {
			return nil, errHeader
		}
		hasSequence, hasEntryPoint, err := d.readExtradata(stream.Extradata)
		if err != nil {
			return nil, err
		}
		if !hasSequence || !hasEntryPoint {
			return nil, errHeader
		}
		d.hasSprites = isImage
	} else {
		if len(stream.Extradata) == 0 {
			return nil, errHeader
		}
		r := bitio.NewReader(stream.Extradata)
		if err := d.sequence.read(&r); err != nil {
			return nil, err
		}
		if isImage && !d.hasSprites {
			return nil, picture.Unsupported("image without sprites")
		}
	}
	isAdvanced := d.profile == profileAdvanced
	d.Stream.Profile = avcodec.KnownGrade(int(d.profile))
	if isAdvanced {
		d.Stream.Level = avcodec.KnownGrade(d.level)
	}
	isTransposed := isAdvanced || d.hasFastTransform
	d.scan, d.transforms = newScanTables(isTransposed, isAdvanced), newOldTransforms()
	if isTransposed {
		d.transforms = newTransforms()
	}
	d.lowDelay = d.mostBPictures == 0 || d.hasSprites
	d.Stream.PixelFormat, d.Stream.Color.Location = avutil.PixelFormatYUV420P, avutil.ChromaLeft
	d.Stream.VideoDelay = min(d.mostBPictures, 1)
	d.mbHeight = (d.Stream.Height + 15) >> 4
	if isImage {
		var err error
		d.sprites, err = newSprites(d.Stream.Width, d.Stream.Height, width, height)
		if err != nil {
			return nil, err
		}
		d.Stream.Width, d.Stream.Height = width, height
	}
	return d, nil
}

// Close implements [avcodec.Closer].
func (d *decoder) Close() { d.removePictures() }

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet == nil {
		return d.showLast(avutil.NoTimestamp, emit)
	}
	data := packet.Data
	if end := len(data) - 4; end >= 0 && binary.BigEndian.Uint32(data[end:]) == codeEnd {
		data = data[:end]
	}
	if len(data) == 0 {
		return d.showLast(packet.DTS, emit)
	}
	d.lastPacket = avcodec.Packet{PTS: packet.PTS, DTS: packet.DTS, Duration: packet.Duration, Discard: packet.Discard}
	p, err := d.decodePacket(data)
	if err != nil || p == nil {
		return err
	}
	if d.sprites != nil {
		return d.showSprites(emit)
	}
	return d.show(p, packet.DTS, emit)
}

// showLast shows the last picture, which waits for possible B-pictures.
//
// Parameters:
//   - time: refer to show.
//   - emit: refer to [avcodec.Decoder].
func (d *decoder) showLast(time int64, emit func(*avutil.Frame) error) error {
	if d.lowDelay || d.next == nil {
		return nil
	}
	defer d.replace(&d.next, nil)
	return d.show(d.next, time, emit)
}

// show gives a picture to the user.
//
// Parameters:
//   - p: the picture.
//   - time: the decoding time of the packet that completed the output of the picture.
//   - emit: refer to [avcodec.Decoder].
func (d *decoder) show(p *shown, time int64, emit func(*avutil.Frame) error) error {
	if p.isDiscarded {
		return nil
	}
	f := p.frame.Share()
	defer f.Release()
	f.Width, f.Height = d.Stream.Width, d.Stream.Height
	f.PTS, f.Duration = d.times.Guess(p.time, time), p.duration
	return emit(f)
}

// slice is a part of a picture after the first one.
type slice struct {
	r   bitio.Reader
	row int // The first row of macroblocks. The rows of the second field come after those of the first field.
}

// slices has the parts of a packet.
type slices struct {
	list   []slice
	second int // The index of the first slice of the second field. It is zero if there is no second field.
}

// add adds a slice.
//
// Parameters:
//   - data: the data.
//   - row: refer to slice. It is negative if the row is in the data.
func (s *slices) add(data []byte, row int) {
	r := bitio.NewReader(data)
	if row < 0 {
		row = int(r.Bits(9))
	}
	s.list = append(s.list, slice{r, row})
}

// addField adds a second field.
//
// Parameters: refer to add.
func (s *slices) addField(data []byte, row int) {
	s.second = len(s.list)
	s.add(data, row)
}

// divide finds the parts of a packet, and starts to read the first one.
//
// Parameters:
//   - data: the packet.
func (d *decoder) divide(data []byte) (s slices, err error) {
	if !d.hasUnits {
		d.r.Reader = bitio.NewReader(data)
		return s, nil
	}
	if cap(d.data) < len(data) {
		d.data = make([]byte, 0, len(data))
	}
	d.data = d.data[:0]
	// clean returns data without the bytes that prevent false start codes.
	clean := func(data []byte) []byte {
		start := len(d.data)
		d.data = unescape(d.data, data)
		return d.data[start:]
	}
	const bothFields = 0xC0
	if len(data) > 2 && data[0] == 0 && data[1] == 0 && data[2] == 1 {
		var first []byte
		for u := range units(data) {
			switch u.code {
			case codeFrame:
				first = clean(u.data)
			case codeField:
				s.addField(clean(u.data), (d.Stream.Height+31)>>5)
			case codeSlice:
				s.add(clean(u.data), -1)
			case codeEntryPoint:
				first = clean(u.data)
				r := bitio.NewReader(first)
				_ = d.readEntryPoint(&r) // As in FFmpeg, the picture can be correct without it.
			}
		}
		d.r.Reader = bitio.NewReader(first)
		return s, nil
	}
	if d.isInterlaced && data[0]&bothFields == bothFields {
		at := nextUnit(data, 0)
		if at == len(data) || data[at+3] != codeField&0xFF {
			return s, errFields
		}
		s.addField(clean(data[at+4:]), (d.mbHeight+1)>>1)
		data = data[:at]
	}
	d.r.Reader = bitio.NewReader(clean(data))
	return s, nil
}

// decodePacket decodes a packet. It returns the picture that comes next in the sequence of the output, or nil.
//
// Parameters:
//   - data: the packet.
func (d *decoder) decodePacket(data []byte) (*shown, error) {
	s, err := d.divide(data)
	if err != nil {
		return nil, err
	}
	if d.hasSprites {
		isNew, isDouble := !d.r.Flag(), d.r.Flag()
		if d.sprites != nil {
			d.sprites.isDouble = isDouble
			if !isNew {
				return d.current, d.sprites.check(d.current)
			}
			// The pictures have a different size than the output.
			output := [2]int{d.sprites.output.width, d.sprites.output.height}
			d.Stream.Width, d.Stream.Height = d.sprites.width, d.sprites.height
			defer func() { d.Stream.Width, d.Stream.Height = output[0], output[1] }()
		}
	}
	if d.width != d.Stream.Width || d.height != d.Stream.Height || d.width == 0 {
		if err := d.resize(); err != nil {
			return nil, err
		}
	}
	d.isSecondField, d.hasFullHeader, d.isFirst = false, false, true
	if err := d.readHeader(); err != nil {
		return nil, err
	}
	d.isFirst = false
	switch {
	case d.sprites != nil && d.kind != avutil.PictureI, d.sprites != nil && d.coding == twoFields:
		return nil, picture.Invalid("type of an image")
	case d.fieldRows() == 0:
		return nil, errSize
	case d.previous == nil && d.isBackward():
		return nil, nil // The reference is absent.
	}
	if err := d.startPicture(); err != nil {
		return nil, err
	}
	d.decodeSlices(&s)
	return d.finish()
}

// readHeader reads the header of a picture, of a field, or of a slice.
func (d *decoder) readHeader() error {
	if d.profile == profileAdvanced {
		return d.readAdvancedHeader()
	}
	return d.header.read(&d.r.Reader)
}

// readAdvancedHeader is readHeader for the advanced profile.
func (d *decoder) readAdvancedHeader() error {
	if d.isSecondField && d.coding == twoFields {
		d.current.frame.Picture = d.secondKind() // As in FFmpeg, the frame has the type of its second field.
	}
	return d.header.readAdvanced(&d.r.Reader)
}

// fieldRows returns the number of rows of macroblocks in the frame, or in one of two fields.
func (d *decoder) fieldRows() int {
	if d.coding == twoFields {
		return d.mbHeight >> 1
	}
	return d.mbHeight
}

// decodeSlices decodes all slices of a picture. It ignores the slices that are damaged.
//
// Parameters:
//   - s: the slices after the first one.
func (d *decoder) decodeSlices(s *slices) {
	rows, hasFields := d.fieldRows(), d.coding == twoFields
	var headerError error
	for i := range len(s.list) + 1 {
		d.isSecondField = i > 0 && s.list[i-1].row >= rows
		if d.isSecondField && !hasFields {
			d.isSecondField = false
			continue
		}
		if i > 0 {
			d.hasFullHeader = false
			if hasFields && i == s.second+1 {
				headerError = d.readAdvancedHeader()
			} else if d.r.Flag() {
				d.hasFullHeader = true
				headerError = d.readAdvancedHeader()
			}
		}
		if headerError != nil {
			continue
		}
		d.startRow, d.endRow = 0, rows
		if i > 0 {
			d.startRow = s.list[i-1].row % rows
		}
		if hasFields && !d.isSecondField {
			if i == len(s.list) {
				continue // The second field is absent.
			}
			if i != s.second {
				d.endRow = s.list[i].row % rows
			}
		} else if i < len(s.list) {
			d.endRow = s.list[i].row % rows
		}
		if d.endRow <= d.startRow || !d.isIntra() && !d.isSkipped && d.patternVLC == nil {
			continue
		}
		d.setTargets()
		d.setReferences()
		d.decodeSlice()
		if i < len(s.list) {
			d.r.Reader = s.list[i].r
		}
	}
	d.isSecondField = false
	if hasFields && !d.isBackward() {
		d.opposite, d.nextOpposite = d.nextOpposite, d.opposite
	}
}

// setTargets selects the rows and the parts of the tables for the present slice.
func (d *decoder) setTargets() {
	d.halfLuma, d.halfChroma, d.halfMacroblocks = 0, 0, 0
	if d.isSecondField {
		d.halfLuma = d.blockStride * d.mbHeight
		d.halfChroma = d.mbStride * d.mbHeight >> 1
		d.halfMacroblocks = d.halfChroma
	}
	for i := range d.targets {
		p := &d.current.planes[i]
		d.targets[i] = target{p.Pix, p.Stride}
		if d.coding == twoFields {
			d.targets[i].stride *= 2
			if d.isBottom {
				d.targets[i].pix = p.Pix[p.Stride:]
			}
		}
	}
}

// finish completes the present picture. It returns the picture that comes next in the sequence of the output, or nil.
func (d *decoder) finish() (*shown, error) {
	// As in FFmpeg, an intra picture that is not a reference has its type only after a complete header.
	isBackward := d.isBackward() && (d.kind != avutil.PictureBI || d.isComplete)
	if isBackward && d.status.Broken() {
		return nil, errData
	}
	if d.sprites != nil {
		return d.current, nil
	}
	if d.coding != twoFields {
		d.repair()
	}
	if isBackward || d.lowDelay {
		return d.current, nil
	}
	return d.previous, nil
}
