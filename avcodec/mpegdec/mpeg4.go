// Decoder for MPEG-4 part 2
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2002-2010 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/mpeg4videodec.c, libavcodec/mpeg4video.c and libavcodec/h263dec.c in FFmpeg 9.1.

package mpegdec

import (
	"bytes"
	"errors"
	"math/bits"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/mpeg4video"
	"github.com/avsuite-go/ffmpeg/avcodec/mpegtables"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// mpeg4 is the decoder for MPEG-4 part 2.
type mpeg4 struct {
	h263
	headers mpeg4video.Headers
	format  avutil.PixelFormat // The format of the first picture.
	studio  *studio            // The decoder for the profile for studios, or nil.

	// The packets of DivX can have a P-picture and a B-picture. The next packet then has no picture.
	waiting     []byte // The second picture.
	usesWaiting bool

	// These fields are for errors in some encoders.
	errors mpeg4Errors

	limitsMeans  bool // Refer to [mpeg4.storeMean].
	hasMeanCodes bool // The mean values of the macroblock have their own codes.
	isParted     bool // The slices of the picture have three parts.
	reads        [2]*runTable
	remaining    int         // The number of macroblocks up to the end of the slice, for slices with parts.
	lastVectors  [2][2]point // For each direction and field, the last vector in a B-picture.
	quarters     blocks.QuarterFilter

	// These tables are for the parts of a slice. They have an element for each macroblock.
	patterns   []uint8 // The blocks with coefficients. Bit 3 tells temporarily that the macroblock has a quantizer.
	directions []uint8 // For each block, one bit tells that the prediction is from above.
}

// mpeg4Errors tells which errors of encoders the stream has.
type mpeg4Errors struct {
	extraFieldFlag bool // There is a flag for the fields also without coefficients.
	roundsChroma   bool // The chroma vector for quarter pixels has a different rounding.
	halvesChroma   bool // The same, with one more kind of rounding.
	oldQuarters    bool // Refer to [blocks.QuarterFilter.MoveOld].
	realEdges      bool // Refer to [decoder.limitChroma].
}

// hugeScore is a value of paddingScore for streams that never end the slices correctly.
const hugeScore = 256 * 256 * 256 * 64

// openMPEG4 returns a decoder for MPEG-4.
//
// Parameters: refer to [avcodec.DecoderDescriptor].
func openMPEG4(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	d := &mpeg4{format: avutil.PixelNone, limitsMeans: true}
	d.initializeH263(stream, d)
	d.Stream.PixelFormat = avutil.PixelNone // The first correct header gives the format.
	d.followsMPEG4 = true
	d.lumaMeans, d.chromaMeans = &mpegtables.MPEG4LumaScales, &mpegtables.MPEG4ChromaScales
	d.Stream.Color.Location = avutil.ChromaLeft
	h := &d.headers
	h.Tag = upper(d.Tag())
	h.Width, h.Height = d.width, d.height
	if len(stream.Extradata) > 0 {
		r := bitio.NewReader(stream.Extradata)
		_ = h.ReadAll(&d.Stream, &r, true) // The packets can contain correct headers.
	}
	d.width, d.height, d.lowDelay = h.Width, h.Height, h.LowDelay
	return d, nil
}

// readHeader implements [format].
func (d *mpeg4) readHeader() error {
	const mostEmpty = 19 // The largest size of a packet without a picture.
	h := &d.headers
	d.endsWithSkipped, d.usesWaiting = false, false
	if waiting := d.waiting; waiting != nil {
		data := d.r.Rest()
		d.waiting = nil
		if h.Packed {
			if at := bytes.Index(data, []byte{0, 0, 1}); at >= 0 && at+3 < len(data) && data[at+3] == 0xB0 {
				waiting = nil // The packet has a complete picture with all headers.
			}
		}
		if waiting != nil && (h.Packed || len(data) <= mostEmpty) {
			d.r, d.usesWaiting = bitio.NewReader(waiting), true
		}
	}
	h.Width, h.Height = d.width, d.height
	err := h.ReadAll(&d.Stream, &d.r, false)
	d.lowDelay = h.LowDelay
	if (h.Width != d.width || h.Height != d.height) && d.width != 0 && d.height != 0 {
		d.mustReset = true // This is also correct if the header is damaged. The next header then gives the size.
	}
	if err != nil {
		if errors.Is(err, mpeg4video.ErrNotCoded) {
			d.endsWithSkipped = h.IsRepeated
			return errNotCoded
		}
		return err
	}
	d.width, d.height = h.Width, h.Height
	d.picture, d.roundsDown, d.topFirst = h.Type, h.RoundsDown, h.TopFirst
	d.hasFields, d.interlaced = h.IsInterlaced, false
	d.quantizer, d.distance, d.position = h.Quantizer, h.Distance, h.Position
	d.isParted, d.partitions = h.HasPartitions && h.Type != avutil.PictureB && !h.IsStudio, h.HasPartitions
	d.isGlobal, d.hasRealEdges = false, d.errors.realEdges
	return nil
}

// prepare implements [format].
func (d *mpeg4) prepare() error {
	if d.picture != avutil.PictureB && d.mbWidth*d.mbHeight/2 > d.r.Left() {
		return errHeader
	}
	if d.format == avutil.PixelNone {
		d.format = d.Stream.PixelFormat
	}
	if d.format != d.Stream.PixelFormat {
		return picture.Unsupported("a change of the pixel format")
	}
	if d.width != d.Stream.Width || d.height != d.Stream.Height || d.mustReset {
		d.hasRealEdges = false
	}
	d.findErrors()
	d.status.Partitioned = d.isParted
	d.reads = [2]*runTable{interRuns(), intraRuns()}
	if d.isParted && d.headers.IsReversible {
		d.reads = [2]*runTable{reversibleInterRuns(), reversibleIntraRuns()}
	}
	return nil
}

// findErrors finds the errors of the encoder of the stream.
func (d *mpeg4) findErrors() {
	h, e := &d.headers, &d.errors
	h.SetEncoder()
	divX, xvid, lavc := h.DivX, h.Xvid, h.Lavc
	if h.Tag == "XVIX" {
		e.extraFieldFlag = true
	}
	if h.Tag == "UMP4" {
		h.FixesTimes = true
	}
	if divX.IsKnown && divX.Build < 1814 {
		e.roundsChroma = e.roundsChroma || divX.Number >= 500
		e.halvesChroma = e.halvesChroma || divX.Number > 502
	}
	e.roundsChroma = e.roundsChroma || xvid.Before(2)
	if xvid.Before(4) || divX.IsKnown && divX.Number == 501 && divX.Build == 20020416 {
		d.paddingScore = hugeScore
	}
	e.realEdges = e.realEdges || xvid.Before(13) || lavc.Before(4670) || divX.Before(500)
	if xvid.Before(33) || lavc.Before(4713) {
		d.limitsMeans = false
	}
	e.oldQuarters = e.oldQuarters || lavc.Before(4653)
	// These versions of a different branch of FFmpeg have an error at the edges.
	if n := lavc.Number; lavc.IsKnown && n&0xFF >= 100 && n > 3621476 && n < 3752552 && (n < 3752037 || n > 3752191) {
		d.edgeBug = true
	}
	d.halfChroma = d.halfChroma || divX.IsKnown
	if xvid.IsKnown && !h.IsStudio {
		d.inverse, d.hasMean = blocks.InverseXvid.Best, false
	}
}

// begin implements [format].
func (d *mpeg4) begin() (bool, error) {
	if d.headers.IsStudio {
		d.decodeStudio()
		return true, nil
	}
	if count := d.mbWidth * d.mbHeight; len(d.patterns) != count {
		d.patterns, d.directions = make([]uint8, count), make([]uint8, count)
	}
	for _, p := range [2]*shown{d.previous, d.next} {
		if p == nil {
			continue
		}
		p.planes[0].Width, p.planes[0].Height = 16*d.mbWidth, 16*d.mbHeight
		if d.hasRealEdges {
			p.planes[0].Width, p.planes[0].Height = d.width, d.height
		}
		d.limitChroma(p, true)
	}
	return false, nil
}

// finish implements [format].
func (d *mpeg4) finish(packet *avcodec.Packet) {
	if d.headers.IsStudio {
		return
	}
	d.repair()
	if !d.headers.Packed {
		return
	}
	at := 0
	if !d.usesWaiting {
		at = min(d.r.Position()/8, len(packet.Data))
	}
	data := packet.Data[at:]
	if len(data) <= 7 {
		return
	}
	const isPredicted = 0x40
	if start := bytes.Index(data[:len(data)-1], []byte{0, 0, 1, 0xB6}); start >= 0 && data[start+4]&isPredicted == 0 {
		d.waiting = slices.Clone(data)
	}
}

// endPicture implements [format].
func (d *mpeg4) endPicture() bool {
	left, position := d.r.Left(), d.r.Position()
	if d.partitions {
		return d.decoder.endPicture()
	}
	if left >= 48 && d.r.Peek(24) == 0x4010 {
		d.paddingScore += 32
	}
	// A correct slice ends with a zero and ones up to the end of the byte.
	if end := d.r.Peek(8) | 0x7F>>(7-position&7); left >= 0 && left < 137 && left != 1 {
		switch {
		case left == 0:
			d.paddingScore += 16
		case end == 0x7F && left <= 8:
			d.paddingScore--
		case end == 0x7F && (position+8)&8 != 0 && left <= 16:
			d.paddingScore += 4
		default:
			d.paddingScore++
		}
	}
	return d.decoder.endPicture()
}

// nextSlice implements [format].
func (d *mpeg4) nextSlice(bool) bool {
	const least = 16 + 1 + 5 + 5 // The smallest number of bits after the marker.
	d.r.Skip(1)
	d.r.Align()
	if !d.findSlice(least, d.readSliceHeader) {
		return false
	}
	d.clearEdges()
	d.lastVectors[0][0], d.lastVectors[1][0] = point{}, point{}
	return true
}

// clearEdges removes the coefficients of the last slice, because the prediction in the next one does not use them.
func (d *decoder) clearEdges() {
	luma, chroma := d.blockAt(d.x, d.y, 0)-d.blockStride-1, d.blockAt(d.x, d.y, 4)-d.mbStride-1
	clear(d.edges[luma:][:2*d.blockStride+1])
	clear(d.edges[chroma:][:d.mbStride+1])
	clear(d.edges[chroma+d.mbStride*(d.mbHeight+1):][:d.mbStride+1])
}

// numberBits returns the size of the number of a macroblock.
func (d *mpeg4) numberBits() int { return max(bits.Len(uint(d.mbWidth*d.mbHeight-1)), 1) }

// readSliceHeader reads the marker and the header of a slice. The result is false if the header is damaged.
func (d *mpeg4) readSliceHeader() bool {
	const least = 20 // The smallest size of a header.
	if d.r.Left() < least || d.r.Zeros(32) != d.headers.MarkerZeros() {
		return false
	}
	first, quantizer := d.headers.ReadSliceHeader(&d.r, d.numberBits(), d.mbWidth*d.mbHeight)
	if quantizer != 0 {
		d.quantizer = quantizer
	}
	if first == 0 {
		return false
	}
	d.x, d.y = first%d.mbWidth, first/d.mbWidth
	return true
}

// typeNumbers has the number of each type of picture for the marker of a slice.
var typeNumbers = map[avutil.PictureType]int{avutil.PictureI: 1, avutil.PictureP: 2, avutil.PictureB: 3, avutil.PictureS: 4}

// findMarker looks for the end of the slice. It returns zero if the slice continues, and else the number of the first macroblock
// after the marker. The number is negative if it is damaged.
func (d *mpeg4) findMarker() int {
	if d.noPadding && !d.headers.HasMarkers {
		return 0
	}
	r := &d.r
	next := r.Peek(16)
	if next > 0x7F00 {
		return 0 // This is not the start of a marker, or of the bits before it.
	}
	// Skip the macroblocks that have no contents.
	if d.picture != avutil.PictureB && !d.isParted {
		for number := typeNumbers[d.picture]; next <= 0xFF && next>>(8-number) == 1; next = r.Peek(16) {
			r.Skip(8 + number)
		}
	}
	count, used := d.mbWidth*d.mbHeight, r.Position()&7
	if r.Left() <= 8 {
		if next>>8|0x7F>>(7-used) == 0x7F {
			return count
		}
		return 0
	}
	if next != 0x7F00<<used&0x7F00 {
		return 0
	}
	marker := *r
	marker.Skip(1)
	marker.Align()
	zeros := marker.Zeros(32)
	number := int(marker.Bits(d.numberBits()))
	if zeros > 32 || number == 0 || number > count || marker.Left() < 6 {
		number = -1
	}
	if zeros < d.headers.MarkerZeros() {
		return 0
	}
	return number
}

// readMacroblock implements [format].
func (d *mpeg4) readMacroblock() result {
	if d.isParted {
		return d.readLastPart()
	}
	r, h := &d.r, &d.headers
	var pattern int
	switch d.picture {
	case avutil.PictureP, avutil.PictureS:
		code := typeStuffing
		for code == typeStuffing {
			if r.Flag() {
				d.skipPredicted()
				return d.endSlice()
			}
			code = int(r.VLC(interTypes()))
		}
		if code < 0 {
			return resultError
		}
		if d.intra = code&typeIntra != 0; d.intra {
			return d.readIntra(code&3, code&typeQuantizer != 0)
		}
		d.clearBlocks()
		hasFour := code&typeFour != 0
		d.isGlobal = h.HasGlobalMotion() && !hasFour && r.Flag()
		luma := int(r.VLC(lumaPatterns()))
		if luma < 0 {
			return resultError
		}
		pattern = d.interPattern(code&3, luma)
		if code&typeQuantizer != 0 {
			d.readQuantizer()
		}
		if h.IsInterlaced && (pattern != 0 || d.errors.extraFieldFlag) {
			d.interlaced = r.Flag()
		}
		if !d.readPredicted(hasFour) {
			return resultError
		}
	case avutil.PictureB:
		var ok bool
		if pattern, ok = d.readBoth(); !ok {
			return resultError
		}
		if !d.isCoded {
			return d.endSlice()
		}
	default:
		code := intraTypeStuffing
		for code == intraTypeStuffing {
			code = int(r.VLC(intraTypes()))
		}
		if code < 0 {
			return resultError
		}
		d.intra = true
		return d.readIntra(code&3, code&intraTypeQuantizer != 0)
	}
	return d.readPattern(pattern)
}

// readPattern reads the coefficients of a macroblock.
//
// Parameters:
//   - pattern: the blocks with coefficients. The highest of the 6 bits is for the first block.
func (d *mpeg4) readPattern(pattern int) result {
	for n := range d.blocks {
		if !d.readCoefficients(n, pattern<<n&32 != 0) {
			return resultError
		}
	}
	return d.endSlice()
}

// endSlice looks for the end of the slice after a macroblock.
func (d *mpeg4) endSlice() result {
	next := d.findMarker()
	if next == 0 {
		return resultNext
	}
	// A B-picture does not have the macroblocks that the subsequent picture skips.
	if following := d.mb + 1; following < next && d.picture == avutil.PictureB && following < len(d.next.skipped) && d.next.skipped[following] {
		return resultNext
	}
	return resultEnd
}

// skipPredicted makes a macroblock without data in a P-picture.
func (d *mpeg4) skipPredicted() {
	d.isGlobal = d.headers.HasGlobalMotion()
	d.skip(d.isGlobal)
	if d.isGlobal {
		d.current.kinds[d.mb] |= kindGlobal
		d.vectors[0][0] = d.averageVector()
		return
	}
	d.current.skipped[d.mb] = true
}

// readIntra reads an intra macroblock after its type.
//
// Parameters: refer to [h263.readIntra].
func (d *mpeg4) readIntra(chroma int, hasQuantizer bool) result {
	d.current.kinds[d.mb] = kindIntra
	if d.predictsAC = d.r.Flag(); d.predictsAC {
		d.current.kinds[d.mb] |= kindACPredicted
	}
	luma := int(d.r.VLC(lumaPatterns()))
	if luma < 0 {
		return resultError
	}
	d.hasMeanCodes = d.quantizer < d.headers.MeanLimit
	if hasQuantizer {
		d.readQuantizer()
	}
	if d.headers.IsInterlaced {
		d.interlaced = d.r.Flag()
	}
	d.clearBlocks()
	return d.readPattern(luma<<2 | chroma)
}

// readPart reads one part of a vector.
//
// Parameters:
//   - prediction: the prediction.
//   - direction: 0 for forward, and 1 for backward.
func (d *mpeg4) readPart(prediction, direction int) int {
	size := d.headers.ForwardSize
	if direction == 1 {
		size = d.headers.BackwardSize
	}
	return d.readVectorPart(prediction, size)
}

// readForward reads a vector of a P-picture. The result is false if it is damaged.
//
// Parameters:
//   - prediction: the prediction.
func (d *mpeg4) readForward(prediction point) (point, bool) {
	x := d.readPart(prediction.x, 0)
	if x == noVector {
		return point{}, false
	}
	y := d.readPart(prediction.y, 0)
	return point{x, y}, y != noVector
}

// readPredicted reads the motion of a macroblock in a P-picture. The result is false if it is damaged.
//
// Parameters:
//   - hasFour: each luma block has a vector.
func (d *mpeg4) readPredicted(hasFour bool) (ok bool) {
	k := &d.current.kinds[d.mb]
	*k = kindForward
	switch {
	case hasFour:
		*k |= kindFour
		d.parts = kindFour
		return d.readFour()
	case d.isGlobal:
		*k |= kindGlobal
		d.vectors[0][0] = d.averageVector()
	case d.headers.IsInterlaced && d.r.Flag():
		*k |= kindField | kindInterlaced
		d.parts = kindField
		d.fields[0] = [2]int{int(d.r.Bit()), int(d.r.Bit())}
		prediction := d.predictVector(0, 0)
		prediction.y /= 2
		for i := range 2 {
			if d.vectors[0][i], ok = d.readForward(prediction); !ok {
				return false
			}
		}
	default:
		d.vectors[0][0], ok = d.readForward(d.predictVector(0, 0))
		return ok
	}
	return true
}

// readFour reads the vectors of the four luma blocks. The result is false if a vector is damaged.
func (d *mpeg4) readFour() bool {
	for n := range 4 {
		v, ok := d.readForward(d.predictVector(n, 0))
		if !ok {
			return false
		}
		d.vectors[0][n], d.current.vectors[0][d.at[n]] = v, v.vector()
	}
	return true
}

// bothKinds has the types of the macroblocks in a B-picture. The index is the number of zeros in the code.
var bothKinds = [4]kind{kindDirect, kindForward | kindBackward, kindBackward, kindForward}

// readBoth reads a macroblock of a B-picture up to the coefficients. It returns the pattern of the blocks, and false if the
// macroblock is damaged.
func (d *mpeg4) readBoth() (pattern int, ok bool) {
	r := &d.r
	d.intra, d.isGlobal = false, false
	if d.x == 0 {
		d.lastVectors = [2][2]point{}
	}
	if d.next.skipped[d.mb] {
		d.skip(false)
		return 0, true
	}
	if r.Flag() {
		d.setDirectMotion(point{})
		return 0, true
	}
	hasNoPattern := r.Flag()
	zeros := bits.LeadingZeros32(r.Peek(4) << 28)
	if zeros >= len(bothKinds) {
		return 0, false
	}
	r.Skip(zeros + 1)
	k := bothKinds[zeros]
	if !hasNoPattern {
		d.clearBlocks()
		pattern = int(r.Bits(6))
	}
	isDirect := k.has(kindDirect)
	if !isDirect && pattern != 0 && r.Flag() {
		d.setQuantizer(d.quantizer + 4*int(r.Bit()) - 2)
	}
	if d.headers.IsInterlaced {
		if pattern != 0 {
			d.interlaced = r.Flag()
		}
		if !isDirect && r.Flag() {
			d.parts = kindField
			k |= kindField | kindInterlaced
			for direction, has := range [2]bool{k.has(kindForward), k.has(kindBackward)} {
				if has {
					d.fields[direction] = [2]int{int(r.Bit()), int(r.Bit())}
				}
			}
		}
	}
	if isDirect {
		x := d.readVectorPart(0, 1)
		d.setDirectMotion(point{x, d.readVectorPart(0, 1)})
		return pattern, true
	}
	d.forward, d.backward = k.has(kindForward), k.has(kindBackward)
	for direction, has := range [2]bool{d.forward, d.backward} {
		if has {
			d.readBackAndForth(direction)
		}
	}
	d.current.kinds[d.mb] = k
	return pattern, true
}

// readBackAndForth reads the vectors for one direction of a macroblock in a B-picture. The decoder also uses damaged vectors, as
// FFmpeg does.
//
// Parameters:
//   - direction: 0 for forward, and 1 for backward.
func (d *mpeg4) readBackAndForth(direction int) {
	last, vectors := &d.lastVectors[direction], &d.vectors[direction]
	if d.parts == kindField {
		for i := range last {
			x := d.readPart(last[i].x, direction)
			vectors[i] = point{x, d.readPart(last[i].y/2, direction)}
			last[i] = point{x, 2 * vectors[i].y}
		}
		return
	}
	x := d.readPart(last[0].x, direction)
	vectors[0] = point{x, d.readPart(last[0].y, direction)}
	*last = [2]point{vectors[0], vectors[0]}
}

// setDirectMotion calculates the vectors of a macroblock in a B-picture from those of the subsequent picture.
//
// Parameters:
//   - change: the function adds this vector to the forward vectors.
func (d *mpeg4) setDirectMotion(change point) {
	next, h := d.next, &d.headers
	d.forward, d.backward = true, true
	k := kindDirect | kindForward | kindBackward
	// divide returns the vectors for the vector v of the subsequent picture and the times of the pictures.
	divide := func(v point, distance, position int) (forward, backward point) {
		part := func(v, change int) (int, int) {
			forward := v*position/distance + change
			if change != 0 {
				return forward, forward - v
			}
			return forward, v * (position - distance) / distance
		}
		forward.x, backward.x = part(v.x, change.x)
		forward.y, backward.y = part(v.y, change.y)
		return forward, backward
	}
	switch kinds := next.kinds[d.mb]; {
	case kinds.has(kindFour):
		k |= kindFour
		d.parts = kindFour
		for n, at := range d.at[:4] {
			d.vectors[0][n], d.vectors[1][n] = divide(next.vectors[0][at].point(), d.distance, d.position)
		}
	case kinds.has(kindField):
		k |= kindField | kindInterlaced
		d.parts = kindField
		for i := range 2 {
			field := int(next.fields[d.mb][i])
			d.fields[0][i], d.fields[1][i] = field, i
			// The distance also depends on the order of the fields.
			later := i - field
			if !h.TopFirst {
				later = -later
			}
			d.vectors[0][i], d.vectors[1][i] = divide(d.fieldVectors[d.mb][i].point(), h.FieldDistance+later, h.FieldPosition+later)
		}
	default:
		forward, backward := divide(next.vectors[0][d.at[0]].point(), d.distance, d.position)
		d.vectors = [2][4]point{{forward, forward, forward, forward}, {backward, backward, backward, backward}}
		if h.QuarterSample {
			d.parts = kindFour // The chroma has a different rounding for four vectors.
		}
	}
	d.current.kinds[d.mb] = k
	d.noCoefficients()
}
