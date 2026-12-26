// Common parts of the decoders for the MPEG-4 family
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2002-2004 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/h263dec.c, libavcodec/mpegvideo.c and libavcodec/mpegvideo_dec.c in FFmpeg 9.1.

package mpegdec

import (
	"errors"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/conceal"
	"github.com/avsuite-go/ffmpeg/avcodec/mpegtables"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// errNotCoded tells that a packet has no picture. This is not an error of the stream.
var errNotCoded = errors.New("no picture")

// result tells what comes after a macroblock.
type result int

const (
	resultNext   result = iota // The next macroblock.
	resultEnd                  // The end of the slice.
	resultError                // The macroblock is damaged.
	resultTooFar               // The slice does not end where it must.
)

// format has the methods that are different for each codec. A codec embeds [decoder], which has a default for most of them.
type format interface {
	// decodePicture reads the picture of a packet. It returns the picture that the user gets, or nil.
	decodePicture(packet *avcodec.Packet) (*shown, error)
	// readHeader reads the header of a picture. The error is errNotCoded if the packet has no picture.
	readHeader() error
	// prepare does the work between the header and the start of the picture.
	prepare() error
	// begin reads the part of the header for which the decoder needs the tables of the picture. It returns true if the picture is
	// then complete.
	begin() (bool, error)
	// startSlice does the work before the first macroblock of a slice.
	startSlice() error
	// startRow does the work before the first macroblock of a slice or of a row. It returns true if the slice ends there.
	startRow() bool
	// readMacroblock reads a macroblock.
	readMacroblock() result
	// endPicture does the work after the last macroblock. It returns false if the slice must end with a marker.
	endPicture() bool
	// nextSlice goes to the next slice. The result is false if there is none.
	nextSlice(failed bool) bool
	// finish does the work after the picture.
	finish(packet *avcodec.Packet)
	// move predicts a macroblock.
	move(direction int, reference *shown, mode blocks.Mode)
	// addBlock adds the differences of a block to the prediction.
	addBlock(n int, dst []byte, stride int)
}

// decoder is the common part of the decoders.
type decoder struct {
	picture.Base
	layout
	self  format
	times avcodec.TimeGuesser
	r     bitio.Reader

	current, previous, next *shown
	unused                  []*shown // Pictures with memory for tables of the correct size.
	status                  conceal.Status

	// These are the properties of the picture.
	picture         avutil.PictureType
	isDroppable     bool // No picture refers to this one.
	roundsDown      bool
	overlaps        bool // Blocks of the prediction overlap.
	filters         bool // The decoder filters the edges of blocks.
	lowDelay        bool // There are no B-pictures.
	topFirst        bool
	hasFields       bool // The picture is interlaced.
	mustReset       bool // The decoder must make its tables again.
	endsWithSkipped bool // The last packet has no picture.
	isFlipped       bool // The first row is the lowest one.
	noFlush         bool // The last picture never comes, as in FFmpeg.
	lastPacket      avcodec.Packet

	distance, position int // Refer to [shown].

	// These are the properties of the current slice.
	sliceStart           bitio.Reader
	startX, startY       int
	isFirstLine          bool
	quantizer            int
	chromaQuantizer      int
	lumaMean, chromaMean int // The scales of the mean values.
	chromaQuantizers     *[32]uint8
	lumaMeans            *[32]uint8
	chromaMeans          *[32]uint8

	macroblock

	// These tables have an element for each block. Refer to [layout].
	means         []int16     // The mean value of each block, with a scale.
	edges         [][16]int16 // The first column and the first row of each block.
	followsMPEG4  bool        // The predictions are those of MPEG-4, and not those of H.263.
	advancedIntra bool        // The picture has the advanced intra mode of H.263+.
	isIntra       []bool      // The macroblocks for which the tables do not have the initial values.
	skipped       []bool      // The macroblocks for which the stream has no data.
	fieldVectors  [][2]vector // The vectors of the fields in the last picture that is not a B-picture.
	spare         []byte      // The memory for blocks at the border.

	inverse      func(*blocks.Block) // The inverse transform.
	hasMean      bool                // The transform is equal to that of [blocks.WriteMean] if there is only a mean value.
	overlap      [2][]byte           // The memory for the predictions that overlap.
	paddingScore int                 // It becomes smaller for each slice with a correct end.
	noPadding    bool                // The slices possibly do not end with a marker.
	partitions   bool                // The slices possibly have the parts of the macroblocks after each other.
	halfChroma   bool                // Refer to [decoder.moveField].
	hasRealEdges bool                // Refer to [decoder.limitChroma].
	edgeBug      bool                // Refer to [decoder.moveFieldChroma].
	lastMean     [3]int              // The last mean value of each plane for the codecs that do not use the table.
}

// macroblock has the properties of the current macroblock.
type macroblock struct {
	x, y, mb int    // The position, and the number.
	at       [6]int // The indexes of the blocks. Refer to [layout].

	isCoded           bool // It is false for a macroblock that is not in the stream.
	intra             bool
	forward, backward bool // The directions of the motion.
	parts             kind // How many vectors there are: kindFour, kindField, or zero for one vector.
	vectors           [2][4]point
	fields            [2][2]int // The fields to which the vectors refer.
	isGlobal          bool
	interlaced        bool
	predictsAC        bool
	fromLeft          bool // The direction of the prediction in the advanced intra mode.

	blocks [6]blocks.Block
	last   [6]int // The position of the last coefficient of each block in the sequence, or -1.
}

// initialize prepares the common part.
//
// Parameters:
//   - stream: the format of the stream.
//   - self: the decoder.
func (d *decoder) initialize(stream *avcodec.Parameters, self format) {
	d.Base, d.self = picture.NewBase(stream), self
	d.Stream.PixelFormat = avutil.PixelFormatYUV420P
	d.width, d.height = stream.Width, stream.Height
	d.lowDelay = true
	d.lumaMeans, d.chromaMeans, d.chromaQuantizers = &eights, &eights, &same
	d.inverse, d.hasMean = blocks.Inverse.Best, true
	tag := upper(d.Tag())
	d.isFlipped = tag == "GEOV" || tag == "GEOX"
}

// upper returns a code of a codec with capital letters.
//
// Parameters:
//   - tag: the code.
func upper(tag string) string {
	letters := []byte(tag)
	for i, c := range letters {
		if c >= 'a' && c <= 'z' {
			letters[i] = c - 'a' + 'A'
		}
	}
	return string(letters)
}

// eights is the usual scale of the mean values for each quantizer.
var eights = func() (scales [32]uint8) {
	for i := range scales {
		scales[i] = 8
	}
	return scales
}()

// same is the usual quantizer of the chroma for each quantizer of the luma.
var same = func() (quantizers [32]uint8) {
	for i := range quantizers {
		quantizers[i] = uint8(i)
	}
	return quantizers
}()

// resize removes all pictures and prepares the tables for the current size.
func (d *decoder) resize() error {
	d.removePictures()
	if err := avutil.CheckImageSize(d.width, d.height); err != nil {
		return picture.Invalid("size")
	}
	d.unused, d.mustReset = nil, false
	d.layout = newLayout(d.width, d.height)
	count := d.mbWidth * d.mbHeight
	d.means, d.edges = make([]int16, d.blockCount()), make([][16]int16, d.blockCount())
	for i := range d.means {
		d.means[i] = 1024
	}
	d.skipped, d.isIntra = make([]bool, count), make([]bool, count)
	d.status.Skipped, d.fieldVectors = d.skipped, make([][2]vector, count)
	return nil
}

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet == nil {
		return d.flush(emit)
	}
	if len(packet.Data) == 0 {
		return nil
	}
	d.lastPacket = avcodec.Packet{PTS: packet.PTS, DTS: packet.DTS, Duration: packet.Duration, Discard: packet.Discard}
	p, err := d.self.decodePicture(packet)
	if err != nil || p == nil {
		return err
	}
	return d.show(p, packet.DTS, emit)
}

// flush shows the last picture.
//
// Parameters:
//   - emit: refer to [avcodec.Decoder].
func (d *decoder) flush(emit func(*avutil.Frame) error) error {
	p := d.next
	if p == nil || d.noFlush || d.lowDelay && !d.endsWithSkipped {
		return nil
	}
	if d.endsWithSkipped {
		// The time of the last packet gives the correct time for the end of the stream.
		p.time, p.duration, p.isDiscarded = d.lastPacket.PTS, d.lastPacket.Duration, d.lastPacket.Discard
	}
	defer d.replace(&d.next, nil)
	return d.show(p, avutil.NoTimestamp, emit)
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
	if d.isFlipped {
		f.Release()
		var err error
		if f, err = d.NewFlipped(p.frame, 0, p.frame.Height-d.Stream.Height); err != nil {
			return err
		}
	}
	defer f.Release()
	f.Width, f.Height = d.Stream.Width, d.Stream.Height
	if f.SampleAspect.Num == 0 {
		f.SampleAspect = d.Stream.SampleAspect // A header after the picture can have it.
	}
	f.PTS, f.Duration = d.times.Guess(p.time, time), p.duration
	return emit(f)
}

// Close implements [avcodec.Closer].
func (d *decoder) Close() { d.removePictures() }

// decodePicture implements [format].
func (d *decoder) decodePicture(packet *avcodec.Packet) (*shown, error) {
	d.r = bitio.NewReader(packet.Data)
	width, height := d.width, d.height
	if err := d.self.readHeader(); err != nil {
		d.width, d.height = width, height
		if errors.Is(err, errNotCoded) {
			err = nil
		}
		return nil, err
	}
	if d.means == nil {
		if d.Stream.PixelFormat == avutil.PixelNone {
			d.Stream.PixelFormat = avutil.PixelFormatYUV420P
		}
		if err := d.resize(); err != nil {
			return nil, err
		}
	}
	d.Stream.VideoDelay = 1
	if d.lowDelay {
		d.Stream.VideoDelay = 0
	}
	if err := d.self.prepare(); err != nil {
		return nil, err
	}
	if d.width != d.Stream.Width || d.height != d.Stream.Height || d.mustReset {
		if err := d.SetSize(d.width, d.height); err != nil {
			return nil, err
		}
		if err := d.resize(); err != nil {
			return nil, err
		}
	}
	if d.previous == nil && (d.picture == avutil.PictureB || d.isDroppable) {
		return nil, nil
	}
	if err := d.startPicture(packet); err != nil {
		return nil, err
	}
	isComplete, err := d.self.begin()
	if err != nil {
		return nil, err
	}
	if !isComplete {
		d.x, d.y = 0, 0
		failed := !d.decodeSlice()
		for d.y < d.mbHeight && d.self.nextSlice(failed) {
			failed = !d.decodeSlice()
		}
	}
	d.self.finish(packet)
	return d.output(), nil
}

// output returns the picture that comes next in the sequence of the output, or nil.
func (d *decoder) output() *shown {
	if d.picture == avutil.PictureB || d.lowDelay {
		return d.current
	}
	return d.previous
}

// startPicture prepares the pictures for the type in the header.
//
// Parameters:
//   - packet: the packet.
func (d *decoder) startPicture(packet *avcodec.Packet) error {
	p, err := d.newPicture(packet)
	if err != nil {
		return err
	}
	p.frame.Picture, p.frame.Key = d.picture, d.picture == avutil.PictureI
	p.frame.Interlaced, p.frame.TopFieldFirst = d.hasFields, d.topFirst
	p.distance, p.position = d.distance, d.position
	d.replace(&d.current, p)
	if d.picture != avutil.PictureB {
		d.replace(&d.previous, d.next)
		if !d.isDroppable {
			d.replace(&d.next, p)
		}
	}
	if d.previous == nil && d.picture != avutil.PictureI {
		luma := byte(128)
		if d.Stream.ID == avcodec.FLV1 || d.Stream.ID == avcodec.H263 {
			luma = 16
		}
		if d.previous, err = d.newDummy(luma); err != nil {
			return err
		}
	}
	if d.next == nil && d.picture == avutil.PictureB {
		if d.next, err = d.newDummy(0); err != nil {
			return err
		}
	}
	if stride := p.planes[0].Stride; len(d.spare) < 32*stride {
		d.spare = make([]byte, 32*stride)
		d.overlap = [2][]byte{make([]byte, 8*stride), make([]byte, 8*stride)}
	}
	d.status.Start(d.mbWidth, d.mbHeight)
	d.isCoded = true
	return nil
}

// isReference tells if other pictures refer to the current one.
func (d *decoder) isReference() bool { return d.picture != avutil.PictureB && !d.isDroppable }

// prepare implements [format].
func (d *decoder) prepare() error { return nil }

// begin implements [format].
func (d *decoder) begin() (bool, error) { return false, nil }

// startSlice implements [format].
func (d *decoder) startSlice() error { return nil }

// startRow implements [format].
func (d *decoder) startRow() bool { return false }

// endPicture implements [format].
func (d *decoder) endPicture() bool {
	if d.noPadding = d.paddingScore > -2 && !d.partitions; !d.noPadding {
		return false
	}
	if d.r.Left() >= 0 {
		d.status.AddSlice(d.startY*d.mbWidth+d.startX, d.mbHeight*d.mbWidth-1, false)
	}
	return true
}

// nextSlice implements [format].
func (d *decoder) nextSlice(bool) bool { return false }

// finish implements [format].
func (d *decoder) finish(*avcodec.Packet) { d.repair() }

// setQuantizer changes the quantizer and the scales that depend on it.
//
// Parameters:
//   - q: the quantizer. The function limits it to the correct range.
func (d *decoder) setQuantizer(q int) {
	d.quantizer = min(max(q, 1), 31)
	d.chromaQuantizer = int(d.chromaQuantizers[d.quantizer])
	d.lumaMean, d.chromaMean = int(d.lumaMeans[d.quantizer]), int(d.chromaMeans[d.chromaQuantizer])
}

// quantizerOf returns the quantizer of a block.
//
// Parameters:
//   - n: the number of the block.
func (d *decoder) quantizerOf(n int) int {
	if n < 4 {
		return d.quantizer
	}
	return d.chromaQuantizer
}

// meanScale returns the scale of the mean value of a block.
//
// Parameters:
//   - n: the number of the block.
func (d *decoder) meanScale(n int) int {
	if n < 4 {
		return d.lumaMean
	}
	return d.chromaMean
}

// goTo selects a macroblock.
//
// Parameters:
//   - x, y: its position.
func (d *decoder) goTo(x, y int) {
	d.x, d.y, d.mb = x, y, y*d.mbWidth+x
	first, chroma := d.blockAt(x, y, 0), d.blockAt(x, y, 4)
	d.at = [6]int{first, first + 1, first + d.blockStride, first + d.blockStride + 1, chroma, chroma + d.mbStride*(d.mbHeight+1)}
}

// decodeSlice decodes the macroblocks from the current position to the end of the slice. The result is false if the slice has an
// error.
func (d *decoder) decodeSlice() bool {
	d.sliceStart, d.isFirstLine = d.r, true
	d.startX, d.startY = d.x, d.y
	d.setQuantizer(d.quantizer)
	if d.self.startSlice() != nil {
		return false
	}
	first := d.startY*d.mbWidth + d.startX
	for ; d.y < d.mbHeight; d.y++ {
		if d.self.startRow() {
			d.status.AddSlice(first, d.y*d.mbWidth+d.x-1, false)
			return true
		}
		for ; d.x < d.mbWidth; d.x++ {
			d.goTo(d.x, d.y)
			if d.x == d.startX && d.y == d.startY+1 {
				d.isFirstLine = false
			}
			d.startMacroblock()
			result := d.self.readMacroblock()
			d.updateTables()
			switch result {
			case resultError:
				d.addSlice(first, d.mb, true)
				return false
			case resultTooFar:
				d.addSlice(first, d.mb+1, false)
				return false
			}
			d.reconstruct()
			if d.filters {
				d.filterEdges()
			}
			if result == resultEnd {
				d.paddingScore--
				d.addSlice(first, d.mb, false)
				if d.x++; d.x == d.mbWidth {
					d.x, d.y = 0, d.y+1
				}
				return true
			}
		}
		d.x = 0
	}
	if d.self.endPicture() {
		return true
	}
	d.addSlice(first, d.y*d.mbWidth+d.x, false)
	return false
}

// startMacroblock sets the usual properties of a macroblock.
func (d *decoder) startMacroblock() { d.forward, d.backward, d.parts = true, false, 0 }

// addSlice stores the result of a slice.
//
// Parameters: refer to [conceal.Status.AddSlice].
func (d *decoder) addSlice(first, last int, failed bool) {
	if !d.status.Partitioned {
		d.status.AddSlice(first, last, failed)
		return
	}
	// The other parts come before the first macroblock of the slice.
	if failed {
		d.status.AddParts(first, last, 0, conceal.Texture)
	} else {
		d.status.AddParts(first, last, conceal.Texture, 0)
	}
}

// updateTables stores the properties of the current macroblock for the prediction of the next ones.
func (d *decoder) updateTables() {
	if d.followsMPEG4 || d.advancedIntra {
		if d.intra {
			d.isIntra[d.mb] = true
		} else {
			d.resetIntra()
		}
	}
	if d.picture != avutil.PictureB {
		d.storeVector()
	}
}

// resetIntra sets the initial values in the tables for the intra prediction, if an intra macroblock changed them.
func (d *decoder) resetIntra() {
	if !d.isIntra[d.mb] {
		return
	}
	d.isIntra[d.mb] = false
	for n, at := range d.at {
		d.means[at] = 1024
		// Only blocks of the same macroblock can use the edges of the first one, thus it does not change in FFmpeg.
		if n != 0 {
			d.edges[at] = [16]int16{}
		}
	}
}

// reconstruct makes the pixels of the current macroblock.
func (d *decoder) reconstruct() {
	p := d.current
	p.quantizers[d.mb] = uint8(d.quantizer)
	d.skipped[d.mb] = !d.isCoded || !d.isReference()
	d.isCoded = true
	stride, chromaStride := p.planes[0].Stride, p.planes[1].Stride
	luma := p.planes[0].Pix[16*(d.y*stride+d.x):]
	step, next := stride, 8*stride // The distance between two rows of a block, and to the blocks below.
	if d.interlaced {
		step, next = 2*stride, stride
	}
	put := (*decoder).putBlock
	if !d.intra {
		d.predict()
		put = func(d *decoder, n int, dst []byte, stride int) {
			if d.last[n] >= 0 {
				d.self.addBlock(n, dst, stride)
			}
		}
	}
	put(d, 0, luma, step)
	put(d, 1, luma[8:], step)
	put(d, 2, luma[next:], step)
	put(d, 3, luma[next+8:], step)
	for i := 1; i < 3; i++ {
		put(d, 3+i, p.planes[i].Pix[8*(d.y*chromaStride+d.x):], chromaStride)
	}
}

// putBlock writes an intra block.
//
// Parameters:
//   - n: the number of the block.
//   - dst: gets the pixels.
//   - stride: the distance between two rows.
func (d *decoder) putBlock(n int, dst []byte, stride int) {
	b := &d.blocks[n]
	if d.last[n] <= 0 && !d.predictsAC && d.hasMean {
		blocks.WriteMean(dst, stride, b[0])
		return
	}
	d.inverse(b)
	blocks.Write.Best(dst, stride, b)
}

// addBlock implements [format].
func (d *decoder) addBlock(n int, dst []byte, stride int) {
	b := &d.blocks[n]
	if d.last[n] == 0 && d.hasMean {
		blocks.AddMean.Best(dst, stride, b[0])
		return
	}
	d.inverse(b)
	blocks.Add.Best(dst, stride, b)
}

// clearBlocks removes the coefficients of the last macroblock.
func (d *decoder) clearBlocks() { clear(d.blocks[:]) }

// skip makes a macroblock without coefficients that uses the pixels at the same position of the previous picture.
//
// Parameters:
//   - isCoded: refer to [macroblock].
func (d *decoder) skip(isCoded bool) {
	d.intra, d.isCoded, d.vectors[0][0] = false, isCoded, point{}
	d.noCoefficients()
	d.current.kinds[d.mb] = kindSkip | kindForward
}

// noCoefficients tells that no block has coefficients.
func (d *decoder) noCoefficients() { d.last = [6]int{-1, -1, -1, -1, -1, -1} }

// filterEdges filters the edges of the current macroblock and of the blocks above it. The filter needs the pixels on both sides
// of an edge, thus the last edges of a macroblock wait for the subsequent macroblocks.
func (d *decoder) filterEdges() {
	p, isLastRow := d.current, d.y+1 == d.mbHeight
	// quantizerOf returns the quantizer of a macroblock, or zero if the stream does not have the macroblock.
	quantizerOf := func(mb int) int {
		if p.kinds[mb].has(kindSkip) {
			return 0
		}
		return int(p.quantizers[mb])
	}
	// first returns the first quantizer if it is not zero.
	first := func(q, other int) int {
		if q != 0 {
			return q
		}
		return other
	}
	luma := func(x, y, quantizer int, down bool) {
		if plane := &p.planes[0]; quantizer != 0 {
			at := (16*d.y+y)*plane.Stride + 16*d.x + x
			blocks.SmoothEdge(plane.Pix, at, plane.Stride, int(mpegtables.EdgeStrengths[quantizer]), down)
		}
	}
	chroma := func(y, quantizer int, down bool) {
		if quantizer != 0 {
			strength := int(mpegtables.EdgeStrengths[d.chromaQuantizers[quantizer]])
			for i := 1; i < 3; i++ {
				plane := &p.planes[i]
				blocks.SmoothEdge(plane.Pix, (8*d.y+y)*plane.Stride+8*d.x, plane.Stride, strength, down)
			}
		}
	}

	center := 0
	if !p.kinds[d.mb].has(kindSkip) {
		center = d.quantizer
	}
	luma(0, 8, center, true)
	luma(8, 8, center, true)
	if d.y > 0 {
		above := quantizerOf(d.mb - d.mbWidth)
		both := first(center, above)
		luma(0, 0, both, true)
		luma(8, 0, both, true)
		chroma(0, both, true)
		luma(8, -8, above, false)
		if d.x > 0 {
			both := first(above, quantizerOf(d.mb-d.mbWidth-1))
			luma(0, -8, both, false)
			chroma(-8, both, false)
		}
	}
	luma(8, 0, center, false)
	if isLastRow {
		luma(8, 8, center, false)
	}
	if d.x > 0 {
		both := first(center, quantizerOf(d.mb-1))
		luma(0, 0, both, false)
		if isLastRow {
			luma(0, 8, both, false)
			chroma(0, both, false)
		}
	}
}
