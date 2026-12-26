// H.261 decoder
// Copyright (c) 2002-2004 Michael Niedermayer <michaelni@gmx.at>
// Copyright (c) 2004 Maarten Daniels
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

// Ported to Go from libavcodec/h261dec.c and libavcodec/h261.c in FFmpeg 9.1.

package mpegdec

import (
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/mpegtables"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are the sizes of the parts of a picture in macroblocks. A picture has one or two columns of groups.
const (
	groupWidth  = 11
	groupHeight = 3
	groupSize   = groupWidth * groupHeight
)

// These numbers follow those of the distances between macroblocks.
const (
	positionStuffing = groupSize + iota
	positionStart    // The start code of the next group.
)

// kindSmooth is a property of a macroblock that only H.261 has: a filter makes the prediction smooth.
const kindSmooth = kindGlobal

// types261 has the types of the macroblocks. The index is the number of zeros in the code. The code ends with a one.
var types261 = [10]kind{
	kindPattern,
	kindForward | kindPattern | kindSmooth,
	kindForward | kindSmooth,
	kindIntra | kindPattern,
	kindPattern | kindQuantizer,
	kindForward | kindPattern | kindSmooth | kindQuantizer,
	kindIntra | kindPattern | kindQuantizer,
	kindForward | kindPattern,
	kindForward,
	kindForward | kindPattern | kindQuantizer,
}

// blockEnd is the symbol for the end of a block in the table of the coefficients. No coefficient has this value.
const blockEnd = runMask

// These are the codes of H.261.
var (
	positions261 = sync.OnceValue(func() *bitio.VLC {
		return bitio.MustVLC(8, mpegtables.List(append(mpegtables.PositionCodes[:], mpegtables.Code{Bits: 15, Length: 11}, mpegtables.Code{Bits: 1, Length: 16})))
	})
	vectors261  = sync.OnceValue(func() *bitio.VLC { return bitio.MustVLC(7, mpegtables.List(mpegtables.VectorCodes261[:])) })
	patterns261 = sync.OnceValue(func() *bitio.VLC { return bitio.MustVLC(9, mpegtables.List(mpegtables.PatternCodes261[:])) })
	runs261     = sync.OnceValue(func() *runTable {
		const escape = 1 // The escape code has 6 bits.
		codes := mpegtables.List(append(mpegtables.RunCodes261[:], mpegtables.Code{Bits: escape, Length: 6}))
		end := bitio.Code{Bits: 2, Length: 2, Symbol: blockEnd}
		return newRunTable(append(codes, end), mpegtables.Runs261[:], mpegtables.Levels261[:], len(mpegtables.Runs261))
	})
)

// h261 is the decoder for H.261. A picture has groups of 33 macroblocks. The vectors have no fractions.
type h261 struct {
	decoder
	group        int  // The number of the group. The first one is 1.
	isAfterStart bool // The start code of the group is not in the bitstream any more.
	position     int  // The number of the macroblock in the group. The first one is 1.
	step         int  // The distance to the last macroblock with data.
	vector       point
	isSmooth     bool
	isDone       []bool // The macroblocks of the picture that have pixels.
	isKey        bool   // The picture ends a frozen picture. All other pictures have a normal prediction.
}

// openH261 returns a decoder for H.261.
//
// Parameters: refer to [avcodec.DecoderDescriptor].
func openH261(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	d := new(h261)
	d.initialize(stream, d)
	d.Stream.FrameRate = avutil.Rational{Num: 30000, Den: 1001}
	d.noFlush = true
	d.picture = avutil.PictureP
	return d, nil
}

// decodePicture implements [format].
func (d *h261) decodePicture(packet *avcodec.Packet) (*shown, error) {
	d.r = bitio.NewReader(packet.Data)
	if err := d.readHeader(); err != nil {
		return nil, err
	}
	if d.width != d.Stream.Width || d.height != d.Stream.Height || d.means == nil {
		if err := d.SetSize(d.width, d.height); err != nil {
			return nil, err
		}
		if err := d.resize(); err != nil {
			return nil, err
		}
	}
	if err := d.startPicture(packet); err != nil {
		return nil, err
	}
	last := 5 // The small format has only the groups 1, 3 and 5.
	if d.isLarge() {
		last = 12
	}
	d.isAfterStart, d.group = false, 0
	d.isDone = append(d.isDone[:0], make([]bool, d.mbWidth*d.mbHeight)...)
	for d.group < last && d.readGroup() {
		d.decodeGroup()
	}
	d.replaceLost()
	if d.isKey {
		d.current.frame.Picture, d.current.frame.Key = avutil.PictureI, true
	}
	return d.current, nil
}

// replaceLost copies the macroblocks without data from the previous picture. FFmpeg keeps the old contents of the memory there.
func (d *h261) replaceLost() {
	for mb, isDone := range d.isDone {
		if !isDone {
			d.goTo(mb%d.mbWidth, mb/d.mbWidth)
			d.skipMacroblock()
		}
	}
}

// isLarge tells if the picture has two columns of groups.
func (d *h261) isLarge() bool { return d.mbWidth > groupWidth }

// readHeader implements [format].
func (d *h261) readHeader() error {
	const startCode, startBits, least = 0x10, 20, 24
	r := &d.r
	for found := uint32(0); ; {
		if r.Left() <= least {
			return picture.Invalid("start of a picture")
		}
		if found = (found<<1 | r.Bit()) & (1<<startBits - 1); found == startCode {
			break
		}
	}
	r.Skip(5 + 2) // The time and the state of the camera.
	d.isKey = r.Flag()
	d.width, d.height = 176, 144
	if r.Flag() {
		d.width, d.height = 352, 288
	}
	r.Skip(2)
	if !skipExtra(r) {
		return errHeader
	}
	return nil
}

// readGroup reads the header of a group. The result is false if it is damaged.
func (d *h261) readGroup() bool {
	r := &d.r
	if !d.isAfterStart {
		if r.Peek(15) != 0 {
			return false
		}
		r.Skip(16)
	}
	d.isAfterStart = false
	d.group = int(r.Bits(4))
	quantizer := int(r.Bits(5))
	if d.isLarge() && (d.group == 0 || d.group > 12) || !d.isLarge() && (d.group > 5 || d.group&1 == 0) || !skipExtra(r) {
		return false
	}
	d.setQuantizer(quantizer)
	d.position, d.step = 0, 0
	return true
}

// decodeGroup decodes the macroblocks of a group.
func (d *h261) decodeGroup() {
	for d.position <= groupSize {
		switch d.readMacroblock() {
		case resultEnd:
			d.skipTo(d.position, groupSize)
			return
		case resultError:
			return
		}
		d.isDone[d.mb] = true
		d.reconstruct()
		d.skipTo(d.position-d.step, d.position-1)
	}
}

// goToPosition selects a macroblock of the group.
//
// Parameters:
//   - i: the number of the macroblock from zero.
func (d *h261) goToPosition(i int) {
	d.goTo((d.group-1)%2*groupWidth+i%groupWidth, (d.group-1)/2*groupHeight+i/groupWidth)
}

// skipTo makes the macroblocks without data.
//
// Parameters:
//   - first, next: the numbers of the first macroblock and of the one after the last macroblock. The numbers start at zero.
func (d *h261) skipTo(first, next int) {
	for i := first; i < next; i++ {
		d.goToPosition(i)
		d.skipMacroblock()
	}
}

// skipMacroblock copies the current macroblock from the previous picture.
func (d *h261) skipMacroblock() {
	d.startMacroblock()
	d.isSmooth = false
	d.skip(false)
	d.isDone[d.mb] = true
	d.reconstruct()
}

// readMacroblock implements [format].
func (d *h261) readMacroblock() result {
	r := &d.r
	step := positionStuffing
	for step == positionStuffing {
		step = int(r.VLC(positions261()))
	}
	if step == positionStart {
		d.isAfterStart = true
		return resultEnd
	}
	if step < 0 {
		if r.Left() <= 7 {
			return resultEnd
		}
		return resultError
	}
	d.step = step + 1
	if d.position += d.step; d.position > groupSize {
		return resultError
	}
	d.goToPosition(d.position - 1)
	d.startMacroblock()
	zeros := r.Zeros(len(types261) - 1)
	if zeros >= len(types261) {
		return resultError
	}
	k := types261[zeros]
	if k.has(kindQuantizer) {
		d.setQuantizer(int(r.Bits(5)))
	}
	d.intra, d.isSmooth = k.has(kindIntra), k.has(kindSmooth)
	if !k.has(kindForward) || d.position%groupWidth == 1 || d.step != 1 {
		d.vector = point{}
	}
	if k.has(kindForward) {
		d.vector = point{d.readVectorPart(d.vector.x), d.readVectorPart(d.vector.y)}
	}
	d.vectors[0][0] = point{2 * d.vector.x, 2 * d.vector.y}
	d.noCoefficients()
	if !k.has(kindPattern) {
		return resultNext
	}
	pattern := 63
	if !d.intra {
		pattern = int(r.VLC(patterns261())) + 1 // A damaged code is a macroblock without coefficients.
	}
	d.clearBlocks()
	for n := range d.blocks {
		if !d.readBlock(&d.blocks[n], n, pattern<<n&32 != 0) {
			return resultError
		}
	}
	return resultNext
}

// readVectorPart reads one part of a vector.
//
// Parameters:
//   - prediction: the prediction.
func (d *h261) readVectorPart(prediction int) int {
	v := int(d.r.VLC(vectors261()))
	if v < 0 {
		return prediction
	}
	if v != 0 && d.r.Flag() {
		v = -v
	}
	if v += prediction; v <= -16 {
		v += 32
	} else if v >= 16 {
		v -= 32
	}
	return v
}

// readBlock reads the coefficients of a block. The result is false if it is damaged.
//
// Parameters:
//   - b: gets the coefficients.
//   - n: the number of the block.
//   - isCoded: the block has coefficients.
func (d *h261) readBlock(b *blocks.Block, n int, isCoded bool) bool {
	r := &d.r
	multiplier, offset := 2*d.quantizer, (d.quantizer-1)|1
	at := -1 // The position of the last coefficient.
	if d.intra {
		mean := int(r.Bits(8))
		if mean&0x7F == 0 {
			return false
		}
		if mean == 255 {
			mean = 128
		}
		b[0], at = int16(8*mean), 0
	} else if isCoded && r.Peek(1) != 0 {
		// The first coefficient has a short code, because the block cannot be empty.
		r.Skip(1)
		if b[0], at = int16(multiplier+offset), 0; r.Flag() {
			b[0] = -b[0]
		}
	}
	for isCoded {
		code := int(r.VLC(runs261().VLC))
		if code == blockEnd {
			break
		}
		if code < 0 {
			return false
		}
		run, level := code&runMask, code>>levelShift
		if level == 0 {
			run, level = int(r.Bits(6))+1, int(r.Signed(8))
		} else if r.Flag() {
			level = -level
		}
		if at += run; at > 63 {
			return false
		}
		b[mpegtables.ZigzagOrder[at]] = scale(level, multiplier, offset)
	}
	d.last[n] = at
	return true
}

// move implements [format].
func (d *h261) move(_ int, reference *shown, mode blocks.Mode) {
	v := d.vectors[0][0]
	d.moveBlock(reference, 0, mode, blocks.Size16, point{16*d.x + v.x/2, 16*d.y + v.y/2}, 0, 16)
	for plane := 1; plane < 3; plane++ {
		d.moveBlock(reference, plane, mode, blocks.Size8, point{8*d.x + v.x/4, 8*d.y + v.y/4}, 0, 8)
	}
	if !d.isSmooth {
		return
	}
	stride := d.current.planes[0].Stride
	for n := range 4 {
		blocks.SmoothPrediction(d.pixels(0, 8*(n&1), 8*(n>>1)), stride)
	}
	for plane := 1; plane < 3; plane++ {
		blocks.SmoothPrediction(d.pixels(plane, 0, 0), d.current.planes[plane].Stride)
	}
}
