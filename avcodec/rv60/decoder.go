// Decoder for RealVideo 6
// Copyright (c) 2007 Mike Melanson, Konstantin Shishkov
// Copyright (C) 2023 Peter Ross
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

// Ported to Go from libavcodec/rv60dec.c in FFmpeg 9.1.

// Package rv60 has the decoder for RealVideo 6, which is also RealMedia HD.
package rv60

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avcodec/realvideo"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{
		Descriptor: avcodec.Descriptor{Name: "rv60", LongName: "RealVideo 6.0", ID: "rv60", Type: avcodec.Video},
		New: func(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
			d := &decoder{Base: picture.NewBase(stream)}
			d.Stream.PixelFormat, d.Stream.VideoDelay = avutil.PixelFormatYUV420P, 1
			d.current, d.last, d.next = &d.pictures[0], &d.pictures[1], &d.pictures[2]
			return d, nil
		},
	})
}

// shown is a picture.
type shown struct {
	picture.Timed
	planes [3]blocks.Plane
}

// decoder decodes a stream.
type decoder struct {
	picture.Base
	pictures [3]shown
	// The pictures: the current one, and the references before and after a B-picture. For a P-picture, next is the older reference.
	current, last, next *shown

	// This is the information from the header of the picture.
	picture          avutil.PictureType
	quantizer        int
	quantizerOffset  int    // The change of the quantizer for the selection of the codes.
	time             uint32 // The time of the picture in the units of the codec.
	hasTwoReferences bool
	offsetKind       int // The type of the codes for the change of the quantizer.
	filters          bool
	filtersChroma    bool

	width, height int // The size of the picture, which is a multiple of 16.

	blocks         []block
	blockStride    int
	units          []unitInformation // The distance between two rows is one half of blockStride.
	topStrengths   []strength        // The strengths of the edges between two rows, for each block.
	leftStrengths  []strength        // The strengths of the edges between two columns.
	strengthStride int

	rows []row
	data [][]byte // The slices.

	// The times of the two references, for the calculation of the times of B-pictures. The first time of each pair is from the file.
	times      [2][2]uint64
	timeFactor uint64
}

// errNoReference shows that a picture that is necessary for the prediction is absent.
var errNoReference = picture.Invalid("reference, it is absent")

// Close implements [avcodec.Closer].
func (d *decoder) Close() {
	for i := range d.pictures {
		d.pictures[i].Set(nil, nil)
	}
}

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet == nil {
		defer d.next.Set(nil, nil)
		return d.Show(&d.next.Timed, avutil.NoTimestamp, emit)
	}
	if len(packet.Data) == 0 {
		return nil
	}
	if err := d.decodePicture(packet); err != nil {
		return err
	}
	if d.picture == avutil.PictureB {
		defer d.current.Set(nil, nil)
		d.current.SetTime(int64(d.times[0][0] + uint64(d.time-uint32(d.times[0][1]))*d.timeFactor))
		return d.Show(&d.current.Timed, packet.DTS, emit)
	}
	d.next.Set(nil, nil)
	d.current, d.next = d.next, d.current
	d.times = [2][2]uint64{d.times[1], {uint64(packet.PTS), uint64(d.time)}}
	if first, second := &d.times[0], &d.times[1]; second[0] > first[0] && second[1] > first[1] {
		d.timeFactor = (second[0] - first[0]) / (second[1] - first[1])
	}
	return d.Show(&d.last.Timed, packet.DTS, emit)
}

// readTernary reads a number from 0 to 2.
//
// Parameters:
//   - r: the data.
func readTernary(r *bitio.Reader) int {
	if !r.Flag() {
		return 0
	}
	return 1 + int(r.Bits(1))
}

// readHeader reads the header of a picture, and returns the size of the picture.
//
// Parameters:
//   - r: the data.
func (d *decoder) readHeader(r *bitio.Reader) (width, height int, err error) {
	if r.Bits(2) != 3 {
		return 0, 0, picture.Invalid("start of the header")
	}
	r.Skip(6)
	kind := [4]avutil.PictureType{avutil.PictureI, avutil.PictureP, avutil.PictureB}[r.Bits(2)]
	if kind == avutil.PictureUnknown {
		return 0, 0, picture.Invalid("picture type")
	}
	d.picture = kind
	d.quantizer = int(r.Bits(6))
	r.Skip(3)
	d.quantizerOffset = int(r.Bits(2))
	r.Skip(3)
	d.time = r.Bits(24)
	width, height = 4*int(r.Bits(11))+4, 4*int(r.Bits(11))
	r.Skip(1)
	d.hasTwoReferences = false
	if kind != avutil.PictureI {
		if r.Flag() {
			r.Skip(3)
		}
		d.hasTwoReferences = r.Flag()
	}
	readTernary(r)
	readTernary(r)
	d.offsetKind = readTernary(r)
	d.filters = r.Flag()
	d.filtersChroma = d.filters && !r.Flag()
	if r.Flag() {
		if count := r.Bits(2); count != 0 {
			r.Skip(2)
			for i := range count {
				r.Skip(8 * 2 << i)
			}
		}
	}
	return width, height, nil
}

// decodePicture decodes the picture of a packet.
//
// Parameters:
//   - packet: the packet.
func (d *decoder) decodePicture(packet *avcodec.Packet) error {
	data := packet.Data
	if start := 8*int(data[0]) + 9; len(data) >= max(start, 9) {
		data = data[start:]
	} else {
		return picture.Invalid("size of the packet")
	}
	r := bitio.NewReader(data)
	width, height, err := d.readHeader(&r)
	if err != nil {
		return err
	}
	if d.picture != avutil.PictureB {
		d.last, d.next = d.next, d.last
	}
	if d.picture != avutil.PictureI && d.last.Frame == nil || d.picture == avutil.PictureB && d.next.Frame == nil {
		return errNoReference
	}
	isResized := width != d.Stream.Width || height != d.Stream.Height
	if err := d.setSize(width, height); err != nil {
		return err
	}
	// After an error, the picture has the time of the packet with the error, as in FFmpeg.
	if d.current.Frame == nil {
		if err := d.newPicture(packet); err != nil {
			return err
		}
	}
	if !isResized { // As in FFmpeg, the first picture with a different size has no type.
		d.current.Frame.Picture = d.picture
		d.current.Frame.Key = d.current.Frame.Key || d.picture == avutil.PictureI
	}
	if err := d.findSlices(&r, data); err != nil {
		return err
	}
	for i := range d.rows {
		d.rows[i].decode(d, i)
	}
	return nil
}

// setSize prepares the lists for a picture.
//
// Parameters:
//   - width, height: the size of the picture.
func (d *decoder) setSize(width, height int) error {
	if s := &d.Stream; width != s.Width || height != s.Height {
		d.Close()
		if err := avutil.CheckImageSize(width, height); err != nil {
			return err
		}
		s.Width, s.Height = width, height
	}
	const alignment = 16
	d.width, d.height = (width+alignment-1)&^(alignment-1), (height+alignment-1)&^(alignment-1)
	columns, rows := (width+unitSize-1)/unitSize, (height+unitSize-1)/unitSize
	const unitBlocks = unitSize / blockSize
	d.blockStride, d.strengthStride = columns*unitBlocks, d.width/blockSize
	d.blocks = reset(d.blocks, d.blockStride*rows*unitBlocks)
	d.units = reset(d.units, len(d.blocks)/4)
	d.topStrengths = reset(d.topStrengths, d.strengthStride*d.height/blockSize)
	d.leftStrengths = reset(d.leftStrengths, len(d.topStrengths))
	if len(d.rows) != rows {
		d.rows, d.data = make([]row, rows), make([][]byte, rows)
	}
	return nil
}

// reset returns a list with zeros. It uses the memory of an earlier list if this is sufficient.
//
// Parameters:
//   - list: the earlier list.
//   - size: the number of elements.
func reset[T any](list []T, size int) []T {
	if cap(list) < size {
		return make([]T, size)
	}
	list = list[:size]
	clear(list)
	return list
}

// newPicture makes a new current picture.
//
// Parameters:
//   - packet: its packet.
func (d *decoder) newPicture(packet *avcodec.Packet) error {
	// The copy of a block from the edge of a reference has the same distance between two rows as the picture. Thus, the picture must be
	// larger than the largest block with the pixels around it.
	f, err := d.NewBlockFrame(max(d.width, 2*unitSize), d.height)
	if err != nil {
		return err
	}
	d.current.Set(f, packet)
	f.Key = false
	for i := range d.current.planes {
		shift := min(i, 1)
		d.current.planes[i] = blocks.Plane{Pix: f.Data[i], Stride: f.Linesize[i], Width: d.width >> shift, Height: d.height >> shift}
	}
	return nil
}

// findSlices reads the sizes of the slices. There is a slice for each row of units.
//
// Parameters:
//   - r: the data after the header.
//   - data: the data from the header.
func (d *decoder) findSlices(r *bitio.Reader, data []byte) error {
	errSize := picture.Invalid("size of a slice")
	width, isLarger := int(r.Bits(5))+1, make([]bool, len(d.rows))
	for i := range isLarger {
		isLarger[i] = r.Flag()
	}
	size, sizes := int64(0), make([]int, len(d.rows))
	for i := range sizes {
		if v := r.Bits(width); i == 0 {
			size = int64(v)
		} else if change := int64(int32(v)); isLarger[i] {
			size += change
		} else {
			size -= change
		}
		if size > math.MaxInt32 || size < int64(min(i, 1)) {
			return errSize
		}
		sizes[i] = int(size)
	}
	start := (r.Position() + 7) / 8
	for i, size := range sizes {
		if start >= len(data) || size > math.MaxInt32-start {
			return errSize
		}
		d.data[i] = data[start:min(start+size, len(data))]
		start += size
	}
	return nil
}

// readOffset reads the change of the quantizer for a unit.
//
// Parameters:
//   - r: the data.
//   - kind: the type of the codes.
func readOffset(r *bitio.Reader, kind int) int {
	switch kind {
	case 0:
		return 0
	case 1:
		if v := readTernary(r); v != 2 {
			return v
		}
		return -1
	}
	if !r.Flag() {
		return 0
	}
	isNegative, v := r.Flag(), int(r.Bits(1))+1
	if isNegative {
		return -v
	}
	return v
}

// setQuantizer prepares for the quantizer of a unit.
//
// Parameters:
//   - quantizer: the quantizer. If it is more than 31, the unit cannot have coefficients.
func (r *row) setQuantizer(quantizer int) {
	if quantizer == r.quantizer && r.codes[0] != nil || quantizer >= len(realvideo.Scales) {
		r.quantizer = quantizer
		return
	}
	r.quantizer, r.set = quantizer, quantizer
	switch offset := r.d.quantizerOffset; {
	case offset >= 2 && quantizer <= 18:
		r.set += 10
	case offset >= 1 && quantizer <= 25:
		r.set += 5
	}
	t := tables()
	r.codes = [2]*realvideo.Codes{&t.intra[realvideo.IntraSets[r.set]], &t.inter[interSet(r.set)]}
	r.scales[0] = realvideo.Scales[quantizer]
	r.scales[1], r.scales[2] = realvideo.ChromaScales(quantizer)
}

// decode decodes the row. After an error, the remaining pixels do not change.
//
// Parameters:
//   - d: the decoder.
//   - y: the number of the row.
func (r *row) decode(d *decoder, y int) {
	r.start(d, d.data[y])
	for x := 0; x < d.width; x += unitSize {
		quantizer := d.quantizer + readOffset(&r.r, d.offsetKind)
		if quantizer < 0 || quantizer >= 64 {
			return
		}
		r.setQuantizer(quantizer)
		r.coded, r.splits = 0, r.allSplits[:0]
		if r.decodeUnit(x, y*unitSize, unitSize) != nil {
			return
		}
		if d.filters {
			r.splits = r.allSplits[:]
			r.filterUnit(x, y*unitSize, unitSize)
		}
	}
}

// start prepares for a new slice.
//
// Parameters:
//   - d: the decoder.
//   - data: the slice.
func (r *row) start(d *decoder, data []byte) {
	r.d, r.r = d, bitio.NewReader(data)
	r.codes[0] = nil // The change of the quantizer can be different.
	const spareRows = unitSize + 5
	if stride := d.current.planes[0].Stride; r.second[0].Stride != stride || len(r.spare) != spareRows*stride {
		r.spare = make([]byte, spareRows*stride)
		for i := range r.second {
			stride := d.current.planes[i].Stride
			r.second[i] = blocks.Plane{Pix: make([]byte, unitSize*stride>>min(i, 1)), Stride: stride}
		}
	}
}
