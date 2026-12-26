// VP7 and VP8 video decoder
// Copyright (C) 2010 David Conrad
// Copyright (C) 2010 Ronald S. Bultje
// Copyright (C) 2010 Fiona Glaser
// Copyright (C) 2012 Daniel Kang
// Copyright (C) 2014 Peter Ross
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

// Ported to Go from libavcodec/vp8.c in FFmpeg 9.1.

// Package vp8 decodes VP8 and VP7 video.
package vp8

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avcodec/vpx"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	register("vp7", "On2 VP7", vp7{})
	register("vp8", "On2 VP8", vp8{})
}

// register adds the decoder for one of the formats.
//
// Parameters:
//   - name, longName: the names of the decoder.
//   - v: the rules of the format.
func register(name, longName string, v version) {
	picture.Register(avcodec.Descriptor{Name: name, LongName: longName, Options: []string{"threads"}},
		func(stream *avcodec.Parameters, options *avutil.Options) (picture.Reader, error) {
			return newDecoder(stream, options, v), nil
		})
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: the options of the decoder.
//   - v: the rules of the format.
func newDecoder(stream *avcodec.Parameters, options *avutil.Options, v version) *decoder {
	d := &decoder{Base: picture.NewBase(stream), version: v, rules: v.rules(), parallel: picture.ReadThreads(options) > 1}
	d.Stream.PixelFormat = avutil.PixelFormatYUV420P
	d.model.order = zigzag
	return d
}

// StillReader reads the VP8 pictures in other formats, such as WebP. All these pictures are key frames.
type StillReader struct{ *decoder }

// NewStillReader makes a reader. The caller can change the pixel format in its parameters to one with an alpha plane. The reader
// does not change this plane.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: the options of the decoder.
func NewStillReader(stream *avcodec.Parameters, options *avutil.Options) StillReader {
	return StillReader{newDecoder(stream, options, vp8{})}
}

// ReadPicture implements [picture.Reader].
func (s StillReader) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	if len(packet.Data) > 0 && packet.Data[0]&1 != 0 {
		return nil, picture.Invalid("type of the frame")
	}
	f, err := s.decoder.ReadPicture(packet)
	if f == nil && err == nil {
		err = picture.Invalid("frame, it is hidden")
	}
	return f, err
}

// version has the parts that are different in the two formats.
type version interface {
	// rules returns the constants of the format.
	rules() rules
	// readHeader reads the header of a frame and prepares the coders for the coefficients.
	readHeader(d *decoder, data []byte) error
	// readSegment decodes the start of a macroblock.
	readSegment(d *decoder, x, y int, m *macroblock)
	// readOther decodes the reference of a macroblock that does not use the previous frame.
	readOther(d *decoder) uint8
	// readVector decodes the vectors of a macroblock.
	readVector(d *decoder, x, y int, m *macroblock)
	// partModel returns the probabilities for the vector of a part.
	partModel(left, above vector) *[3]uint8
}

// rules has the constants of a format, and the functions that use most of the time.
type rules struct {
	above, left     uint8            // The pixels outside the frame.
	keySmallModes   [modeSmall]uint8 // The mode of the small blocks that each mode of a macroblock is equal to, for the contexts.
	vectorBits      int              // The number of bits in a large component of a vector.
	endsAfterZero   bool             // The coder can have the end of a block after a zero.
	alwaysHasMeans  bool             // Macroblocks with parts also have a block with the mean values.
	keepsLeft       bool             // The context to the left continues in the next row.
	readsModesFirst bool             // The modes of all macroblocks are necessary before the pixels.
	isOldFilter     bool             // The loop filter is that of VP7.
	transforms      *transforms
}

// reference is a decoded frame that other frames can use.
type reference struct {
	*avutil.Frame
	planes   [3]blocks.Plane
	segments []uint8 // For each macroblock.
}

// These are the indexes of the frames in a decoder.
const (
	current = iota
	previous
	golden
	alternate
	frames
	noFrame = -1
)

// decoder makes pictures from the packets of a stream.
type decoder struct {
	picture.Base
	version  version
	rules    rules
	parallel bool

	header
	model      model
	savedModel model // The probabilities after a frame that does not keep its changes.
	coder      vpx.Coder
	parts      []vpx.Coder // For the coefficients. The rows of macroblocks use them in turn.
	references [frames]*reference

	columns, rows int
	macroblocks   []macroblock // They have one more row at the start, and one more column at the left side.
	aboveModes    []uint8      // The modes of the small blocks above the current row.
	leftModes     [4]uint8
	aboveFull     [][9]uint8 // The blocks above with coefficients are 1: four for luma, four for chroma and one for the mean values.
	leftFull      [9]uint8
	means         [2]meanPredictor // For the previous frame and the golden frame.
	residue       residue
	lines         [3][]uint8 // The last pixels of the row above before the loop filter, with one more pixel at the start.
	work          workspace
}

// model has the probabilities that frames change.
type model struct {
	segments [3]uint8
	skip     uint8
	inter    uint8
	other    uint8 // The frame is not the previous one.
	golden   uint8 // The frame is not the golden one.
	modes    [4]uint8
	chroma   [3]uint8
	vectors  [2][19]uint8
	tokens   [4][17][3][11]uint8 // The last element of the second index is not in use.
	order    [16]uint8           // The sequence of the coefficients.
}

// resize prepares the decoder for a size.
//
// Parameters:
//   - width, height: the size of the frames in pixels.
func (d *decoder) resize(width, height int) error {
	columns, rows := (width+15)/16, (height+15)/16
	if width == d.Stream.Width && height == d.Stream.Height && columns == d.columns && rows == d.rows {
		return nil
	}
	d.Close()
	d.columns, d.rows = 0, 0
	if err := d.SetSize(width, height); err != nil {
		return err
	}
	d.columns, d.rows = columns, rows
	d.macroblocks = make([]macroblock, (columns+1)*(rows+1))
	d.aboveModes, d.aboveFull = make([]uint8, 4*columns), make([][9]uint8, columns)
	for plane := range d.lines {
		d.lines[plane] = make([]uint8, 1+16*columns+4)
	}
	d.residue = residue{}
	return nil
}

// Close implements [avcodec.Closer].
func (d *decoder) Close() { d.replace([frames]*reference{}) }

// replace changes the references and releases the frames that are not necessary now.
//
// Parameters:
//   - list: the new references.
func (d *decoder) replace(list [frames]*reference) {
	old := d.references
	d.references = list
	for i, r := range old {
		if r == nil || isIn(r, old[:i]) || isIn(r, list[:]) {
			continue
		}
		r.Release()
	}
}

// isIn tells if a list contains a frame.
//
// Parameters:
//   - r: the frame.
//   - list: the list.
func isIn(r *reference, list []*reference) bool {
	for _, other := range list {
		if r == other {
			return true
		}
	}
	return false
}

// newReference makes a frame.
func (d *decoder) newReference() (*reference, error) {
	f, err := d.NewBlockFrame(d.Stream.Width, d.Stream.Height)
	if err != nil {
		return nil, err
	}
	f.Key, f.Picture = d.isKey, avutil.PictureP
	if d.isKey {
		f.Picture = avutil.PictureI
	}
	r := &reference{Frame: f, segments: make([]uint8, d.columns*d.rows)}
	for i := range r.planes {
		size := 16 >> min(i, 1)
		r.planes[i] = blocks.Plane{Pix: f.Data[i], Stride: f.Linesize[i], Width: size * d.columns, Height: size * d.rows}
	}
	return r, nil
}

// ReadPicture implements [picture.Reader].
func (d *decoder) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	if err := d.version.readHeader(d, packet.Data); err != nil {
		return nil, err
	}
	if !d.hasOtherColors {
		d.Stream.Color.Space = avutil.SpaceBT470BG
	}
	d.Stream.Color.Range = avutil.RangeLimited
	if d.isFullRange {
		d.Stream.Color.Range = avutil.RangeFull
	}
	next := d.references
	if !d.isKey && (next[previous] == nil || next[golden] == nil || next[alternate] == nil) {
		return nil, picture.Invalid("frame before the first key frame")
	}
	r, err := d.newReference()
	if err != nil {
		return nil, err
	}
	// These changes are at the same time: the golden frame can change to the old alternate frame, and vice versa.
	for i, source := range []int{golden: d.newGolden, alternate: d.newAlternate} {
		if i < golden || source == noFrame {
			continue
		}
		if next[i] = d.references[source]; source == current {
			next[i] = r
		}
	}
	if d.replacesPrevious {
		next[previous] = r
	}
	next[current] = r
	if err := d.decode(r, d.references[current]); err != nil {
		r.Release()
		return nil, err
	}
	d.replace(next)
	if !d.keepsModel {
		d.model = d.savedModel
	}
	if d.isHidden {
		return nil, nil
	}
	return r.Share(), nil
}

// decode makes the pixels of a frame.
//
// Parameters:
//   - r: gets the pixels.
//   - last: the last frame, which has the segments for a frame without them. It can be nil.
func (d *decoder) decode(r, last *reference) error {
	clear(d.aboveFull)
	d.leftFull = [9]uint8{}
	clear(d.macroblocks[:d.columns+1])
	if d.isKey {
		for i := range d.aboveModes {
			d.aboveModes[i] = smallMean
		}
	}
	for plane := range d.lines {
		line := d.lines[plane]
		for i := range line {
			line[i] = d.rules.above
		}
	}
	d.segments, d.lastSegments = r.segments, nil
	if last != nil {
		d.lastSegments = last.segments
	}

	if d.rules.readsModesFirst {
		for y := range d.rows {
			if d.readModes(y) < d.columns {
				return picture.Invalid("end of the modes")
			}
		}
	}

	// The loop filter can change a row of macroblocks after all pixels of the row are ready. The next row does not use the
	// new pixels.
	var ready chan int
	var done chan struct{}
	if d.level > 0 && d.parallel && d.rows > 1 {
		ready, done = make(chan int, d.rows), make(chan struct{})
		go func() {
			for y := range ready {
				d.filterRow(r, y)
			}
			close(done)
		}()
	}
	// FFmpeg shows a frame with an error in the data. Then the pixels after the error are missing.
	for y := range d.rows {
		if !d.decodeRow(r, y) {
			break
		}
		if ready != nil {
			ready <- y
		} else if d.level > 0 {
			d.filterRow(r, y)
		}
	}
	if ready != nil {
		close(ready)
		<-done
	}
	return nil
}

// decodeRow makes the pixels of a row of macroblocks without the loop filter. It returns false at the end of the data.
//
// Parameters:
//   - r: the frame.
//   - y: the number of the row.
func (d *decoder) decodeRow(r *reference, y int) bool {
	if d.coder.IsExhausted() {
		return false
	}
	if !d.rules.keepsLeft {
		d.leftFull = [9]uint8{}
	}
	count := d.columns
	if d.rules.readsModesFirst {
		for x := range d.columns {
			if d.coder.IsExhausted() {
				count = x
				break
			}
		}
	} else {
		count = d.readModes(y)
	}
	part := &d.parts[y&(len(d.parts)-1)]
	line := d.row(y)
	for x := range line[:count] {
		m := &line[x]
		if !m.skip {
			if part.IsExhausted() {
				return false
			}
			d.readResidue(part, m, x)
		}
		if m.mode <= modeSmall {
			d.predictInside(r, m, x, y)
		} else {
			d.predictFrom(r, m, x, y)
			if !m.skip {
				for plane := range r.planes {
					d.addResidue(plane, r.planes[plane].Pix[d.offset(r, plane, x, y):], r.planes[plane].Stride)
				}
			}
		}
		if m.skip {
			d.skipContexts(m, x)
		}
	}
	if count < d.columns {
		return false
	}
	d.keepLines(r, y)
	return true
}

// row returns the macroblocks of a row.
//
// Parameters:
//   - y: the number of the row.
func (d *decoder) row(y int) []macroblock { return d.macroblocks[d.index(0, y):][:d.columns] }

// index returns the index of a macroblock.
//
// Parameters:
//   - x, y: the position in macroblocks. It can be -1.
func (d *decoder) index(x, y int) int { return (y+1)*(d.columns+1) + x + 1 }

// offset returns the position of a macroblock in a plane.
//
// Parameters:
//   - r: the frame.
//   - plane: the number of the plane.
//   - x, y: the position in macroblocks.
func (d *decoder) offset(r *reference, plane, x, y int) int {
	size := 16 >> min(plane, 1)
	return y*size*r.planes[plane].Stride + x*size
}
