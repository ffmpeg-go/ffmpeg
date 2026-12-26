// Decoder for RealVideo 3 and 4
// Copyright (c) 2007 Mike Melanson, Konstantin Shishkov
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

// Ported to Go from libavcodec/rv34.c in FFmpeg 9.1.

// Package rv34 has the decoders for RealVideo 3 and RealVideo 4. The codecs are similar to H.264. The interface [variant] has the
// steps that are different.
package rv34

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/conceal"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// variant has the steps of the decoder that are different for the two codecs.
type variant interface {
	// readHeader reads the header of a slice.
	readHeader(d *decoder, r *bitio.Reader) (slice, error)
	// readKind reads the type of a macroblock that is not in an I-picture.
	readKind(d *decoder) (kind, error)
	// readModes reads the prediction modes of the 4x4 blocks in a macroblock. The parameter is the position of the first mode.
	readModes(d *decoder, at int) error
	// split divides a motion vector into full pixels and the remaining parts for the luma and the chroma.
	split(v vector) motion
	// moveBoth predicts a block of luma that moves in the two directions by a part of a pixel. The parameter src starts two rows and
	// two columns before the full position.
	moveBoth(d *decoder, dst, src []byte, stride, size int, part point)
	// filterRow applies the loop filter to a row of macroblocks.
	filterRow(d *decoder, y int)
}

// register adds a decoder.
//
// Parameters:
//   - name: the name of the codec.
//   - longName: the name for the user.
//   - open: makes the variant for a stream and completes the decoder.
func register(name, longName string, open func(d *decoder) error) {
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{
		Descriptor: avcodec.Descriptor{Name: name, LongName: longName, ID: avcodec.ID(name), Type: avcodec.Video},
		New: func(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
			d := &decoder{Base: picture.NewBase(stream)}
			d.Stream.PixelFormat, d.Stream.VideoDelay = avutil.PixelFormatYUV420P, 1
			if err := open(d); err != nil {
				return nil, err
			}
			d.current, d.last, d.next = &d.pictures[0], &d.pictures[1], &d.pictures[2]
			d.setSize(stream.Width, stream.Height)
			return d, nil
		},
	})
}

// slice has the data from the header of a slice.
type slice struct {
	picture       avutil.PictureType
	quantizer     int
	set           int // This number has an effect on the set of the codes.
	start         int // The number of the first macroblock.
	width, height int // The size of the picture.
	time          int // The time of the picture. It has 13 bits.
}

// shown is a picture with the information that subsequent pictures use.
type shown struct {
	picture.Timed
	planes     [3]blocks.Plane
	kinds      []kind      // The type of each macroblock.
	quantizers []uint8     // The quantizer of each macroblock.
	vectors    [2][]vector // The motion vectors of the blocks with 8x8 pixels, forward and backward. Refer to [decoder.vectorIndex].
}

// decoder decodes a stream.
type decoder struct {
	picture.Base
	variant
	isOld     bool            // The codec is RealVideo 3.
	taps      *[4]blocks.Taps // The filters for a part of a pixel in one direction.
	bias      *[4][4]int      // The rounding of the chroma for each quarter of a pixel, vertical and horizontal.
	meansOld  *[32]uint8      // The quantizers of the mean values in macroblocks without motion.
	meansNext *[32]uint8      // The same for macroblocks with motion.

	pictures [3]shown
	// The pictures: the current one, and the references before and after it. If the current picture is not a B-picture, it is also the
	// next one.
	current, last, next *shown

	mbWidth, mbHeight int
	vectorStride      int
	status            conceal.Status
	spare             []byte    // Memory for blocks that are partially outside of the reference.
	middle            []byte    // Memory for the result of a first filter.
	mixed             [2][]byte // The predictions from the two references before their weighted mean.

	r              bitio.Reader
	slice          slice
	picture        avutil.PictureType
	left           int  // The number of macroblocks in the slice that are not decoded yet.
	skipped        int  // The number of macroblocks without data, plus one.
	startX, startY int  // The first macroblock of the slice.
	isFirstRow     bool // There is no macroblock of the slice above the current one.

	lastTime, nextTime int // The times of the references.
	weights            weights
	macroblock

	// These lists have a value for each macroblock.
	patterns       []uint16 // The luma blocks with coefficients.
	chromaPatterns []uint8  // The chroma blocks with coefficients.
	edges          []uint16 // The luma blocks for the loop filter.
	choices        []kind   // The types for the prediction of the type in RealVideo 4.

	// The prediction modes of two rows of macroblocks, with one column before the first macroblock.
	modes      []int8
	modeStride int
}

// setSize makes the lists for a size of the pictures.
//
// Parameters:
//   - width, height: the size, which is correct.
func (d *decoder) setSize(width, height int) {
	d.Stream.Width, d.Stream.Height = width, height
	d.mbWidth, d.mbHeight = (width+15)/16, (height+15)/16
	count := d.mbWidth * d.mbHeight
	d.vectorStride = 2*d.mbWidth + 1
	for i := range d.pictures {
		p, size := &d.pictures[i], d.vectorStride*2*d.mbHeight+1
		p.Set(nil, nil)
		p.kinds, p.quantizers = make([]kind, count), make([]uint8, count)
		for j := range p.kinds {
			p.kinds[j] = kindWhole // The macroblocks that are absent in the first pictures have motion.
		}
		p.vectors = [2][]vector{make([]vector, size), make([]vector, size)}
	}
	d.patterns, d.chromaPatterns, d.edges = make([]uint16, count), make([]uint8, count), make([]uint16, count)
	d.choices = make([]kind, count)
	d.modeStride = 4*d.mbWidth + 4
	d.modes = make([]int8, 8*d.modeStride)
	d.status.Skipped = make([]bool, count)
}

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
	isComplete, err := d.decodePicture(packet)
	if err != nil || !isComplete {
		return err
	}
	if d.picture == avutil.PictureB {
		return d.Show(&d.current.Timed, packet.DTS, emit)
	}
	return d.Show(&d.last.Timed, packet.DTS, emit)
}

// sliceTable gives the positions of the slices in a packet.
type sliceTable struct {
	entries []byte // There are 8 bytes for each slice.
	size    int    // The number of bytes after the table.
}

// offset returns the position of a slice after the table, or the end of the data if the slice does not exist.
//
// Parameters:
//   - i: the number of the slice.
func (t *sliceTable) offset(i int) int {
	if 8*i >= len(t.entries) {
		return t.size
	}
	entry := t.entries[8*i:]
	if binary.LittleEndian.Uint32(entry) == 1 {
		return int(int32(binary.LittleEndian.Uint32(entry[4:])))
	}
	return int(int32(binary.BigEndian.Uint32(entry[4:])))
}

// errOffset shows that the position of a slice is not correct.
var errOffset = picture.Invalid("position of a slice")

// decodePicture decodes the picture of a packet. The result is false if the end of the picture is absent.
//
// Parameters:
//   - packet: the packet.
func (d *decoder) decodePicture(packet *avcodec.Packet) (bool, error) {
	count := int(packet.Data[0]) + 1
	if len(packet.Data) < 1+8*count {
		return false, errOffset
	}
	data := packet.Data[1+8*count:]
	table := sliceTable{packet.Data[1:][:8*count], len(data)}
	offset := table.offset(0)
	if offset < 0 || offset > len(data) {
		return false, errOffset
	}
	r := bitio.NewReader(data[offset:])
	first, err := d.readHeader(d, &r)
	if err != nil {
		return false, err
	}
	if first.start != 0 {
		return false, picture.Invalid("header of the first slice")
	}
	if err := d.startPicture(first, packet); err != nil {
		return false, err
	}
	for i := range count {
		start, end := table.offset(i), table.offset(i+1)
		if start < 0 || start > end || end > len(data) {
			break // As in FFmpeg, the decoder repairs the picture when the next one starts.
		}
		last := d.mbWidth * d.mbHeight
		d.left = d.y*d.mbWidth + d.x - d.slice.start
		if i+1 < count {
			after := table.offset(i + 2)
			if after < end || after > len(data) {
				break
			}
			// If the next slice is not correct, it can be a part of this one.
			r := bitio.NewReader(data[end:])
			if next, err := d.readHeader(d, &r); err != nil {
				end = after
			} else {
				last = next.start
			}
		}
		if isLast := d.decodeSlice(data[start:end], last); isLast {
			d.filterRow(d, d.mbHeight-1)
			d.repair()
			d.left = 0
			return true, nil
		}
	}
	return false, nil
}

// startPicture prepares for a new picture.
//
// Parameters:
//   - first: the header of the first slice.
//   - packet: the packet of the picture.
func (d *decoder) startPicture(first slice, packet *avcodec.Packet) error {
	noReference := d.last.Frame == nil && first.picture == avutil.PictureB
	if d.left > 0 && d.current.Frame != nil {
		d.repair() // The end of the last picture is absent.
	}
	if s := &d.Stream; s.Width != first.width || s.Height != first.height {
		if err := avutil.CheckImageSize(first.width, first.height); err != nil {
			return err
		}
		if s.SampleAspect.Num == 0 {
			s.SampleAspect = avutil.Rational{Num: 1, Den: 1}
		}
		// The picture keeps its shape.
		s.SampleAspect = s.SampleAspect.Mul(avutil.Rational{Num: first.height, Den: first.width}.Mul(avutil.Rational{Num: s.Width, Den: s.Height}))
		d.setSize(first.width, first.height)
	}
	if noReference {
		return errNoReference
	}
	d.picture = first.picture
	if d.current == d.next {
		// The current picture can use the memory that no reference uses.
		for i := range d.pictures {
			if p := &d.pictures[i]; p != d.last && p != d.next {
				d.current = p
			}
		}
	}
	if d.picture != avutil.PictureB {
		d.last, d.next = d.next, d.current
	}
	if err := d.newPicture(d.current, packet); err != nil {
		return err
	}
	d.current.Frame.Picture, d.current.Frame.Key = d.picture, d.picture == avutil.PictureI
	for _, p := range []*shown{d.last, d.next} {
		if p.Frame != nil || d.picture == avutil.PictureI {
			continue
		}
		if err := d.newPicture(p, packet); err != nil {
			return err
		}
		for _, pixels := range p.Frame.Data[:3] {
			for i := range pixels {
				pixels[i] = 128
			}
		}
	}
	if d.picture == avutil.PictureB {
		d.weights.set(first.time, d.lastTime, d.nextTime)
	} else {
		d.lastTime, d.nextTime = d.nextTime, first.time
	}
	d.x, d.y = 0, 0
	d.status.Start(d.mbWidth, d.mbHeight)
	return nil
}

// newPicture gives new memory to a picture.
//
// Parameters:
//   - p: the picture.
//   - packet: its packet.
func (d *decoder) newPicture(p *shown, packet *avcodec.Packet) error {
	f, err := d.NewBlockFrame(d.Stream.Width, d.Stream.Height)
	if err != nil {
		p.Set(nil, nil)
		return err
	}
	p.Set(f, packet)
	// The vectors of absent macroblocks are zero, but the other data stays from an earlier picture, as in FFmpeg.
	clear(p.vectors[0])
	clear(p.vectors[1])
	for i := range p.planes {
		shift := min(i, 1)
		p.planes[i] = blocks.Plane{
			Pix: f.Data[i], Stride: f.Linesize[i], Width: 16 * d.mbWidth >> shift, Height: 16 * d.mbHeight >> shift,
		}
	}
	const rows = macroblockSize + 5 // The largest filter reads five more rows.
	if size := rows * f.Linesize[0]; len(d.spare) != size {
		d.spare, d.middle, d.mixed = make([]byte, size), make([]byte, size), [2][]byte{make([]byte, size), make([]byte, size)}
	}
	return nil
}

// decodeSlice decodes a slice. The result is true if it is the last one of the picture, or if it has an error. In the second case,
// the decoder ignores the slices after it.
//
// Parameters:
//   - data: the slice.
//   - end: the number of the first macroblock after the slice.
func (d *decoder) decodeSlice(data []byte, end int) bool {
	d.r = bitio.NewReader(data)
	header, err := d.readHeader(d, &d.r)
	if err != nil || header.picture != d.picture || header.width != d.Stream.Width || header.height != d.Stream.Height {
		return true
	}
	d.slice, d.left, d.skipped = header, end-header.start, 0
	if header.start != d.y*d.mbWidth+d.x {
		d.x, d.y = header.start%d.mbWidth, header.start/d.mbWidth
	}
	for i := range d.modes {
		d.modes[i] = unknownMode
	}
	d.isFirstRow, d.startX, d.startY = true, d.x, d.y
	first := d.y*d.mbWidth + d.x
	for !d.isSliceComplete() {
		if err := d.decodeMacroblock(); err != nil {
			d.status.AddSlice(first, d.y*d.mbWidth+d.x-1, true)
			return true
		}
		if d.x++; d.x == d.mbWidth {
			d.x = 0
			d.y++
			// The modes of the last row are now the modes above.
			half := 4 * d.modeStride
			copy(d.modes[:half], d.modes[half:])
			for i := range d.modes[half:] {
				d.modes[half+i] = unknownMode
			}
			// The filter waits for the prediction from the pixels that it changes.
			if d.y >= 2 {
				d.filterRow(d, d.y-2)
			}
		}
		if d.x == d.startX {
			d.isFirstRow = false
		}
		d.left--
	}
	d.status.AddSlice(first, d.y*d.mbWidth+d.x-1, false)
	return d.y == d.mbHeight
}

// isSliceComplete tells if there are no more macroblocks in the slice.
func (d *decoder) isSliceComplete() bool {
	if d.y >= d.mbHeight || d.left == 0 {
		return true
	}
	if d.skipped > 1 {
		return false
	}
	left := d.r.Left()
	return left <= 0 || left < 8 && d.r.Peek(left) == 0
}

// readStart reads the number of the first macroblock of a slice.
//
// Parameters:
//   - r: the data.
//   - count: the number of macroblocks in the picture.
func readStart(r *bitio.Reader, count int) int {
	for _, size := range [...]struct{ most, bits int }{{0x2f, 6}, {0x62, 7}, {0x18b, 9}, {0x62f, 11}, {0x18bf, 13}} {
		if count-1 <= size.most {
			return int(r.Bits(size.bits))
		}
	}
	return int(r.Bits(14))
}
