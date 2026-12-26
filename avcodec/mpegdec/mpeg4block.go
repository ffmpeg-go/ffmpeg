// The blocks of MPEG-4 part 2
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

// Ported to Go from libavcodec/mpeg4videodec.c and libavcodec/mpegvideo_unquantize.c in FFmpeg 9.1.

package mpegdec

import (
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/mpeg4video"
	"github.com/avsuite-go/ffmpeg/avcodec/mpegtables"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are the tables that only MPEG-4 uses.
var (
	intraRuns = sync.OnceValue(func() *runTable {
		return newRunTable(mpegtables.List(append(mpegtables.IntraRunCodes[:], escapeCode)), mpegtables.IntraRuns[:], mpegtables.IntraLevels[:], 67)
	})
	reversibleInterRuns = sync.OnceValue(func() *runTable {
		return newRunTable(mpegtables.List(mpegtables.ReversibleInterCodes[:]), mpegtables.ReversibleInterRuns[:],
			mpegtables.ReversibleInterLevels[:], 103)
	})
	reversibleIntraRuns = sync.OnceValue(func() *runTable {
		return newRunTable(mpegtables.List(mpegtables.ReversibleIntraCodes[:]), mpegtables.ReversibleIntraRuns[:],
			mpegtables.ReversibleIntraLevels[:], 103)
	})
	// These are the codes for the sizes of the mean values, for the luma and the chroma.
	meanSizes = sync.OnceValue(func() [2]*bitio.VLC {
		const count = 10 // The larger sizes are not possible with 8 bits.
		return [2]*bitio.VLC{
			bitio.MustVLC(firstBits, mpegtables.List(mpegtables.LumaMeanCodes[:count])),
			bitio.MustVLC(firstBits, mpegtables.List(mpegtables.ChromaMeanCodes[:count])),
		}
	})
)

// divideRounded divides a number and rounds the result to the nearest number.
//
// Parameters:
//   - v: the number.
//   - by: the divisor. It is more than zero.
func divideRounded(v, by int) int {
	if v < 0 {
		return (v - by>>1) / by
	}
	return (v + by>>1) / by
}

// stepOf returns the distance between two rows of a plane in the tables.
//
// Parameters:
//   - n: the number of a block.
func (d *decoder) stepOf(n int) int {
	if n < 4 {
		return d.blockStride
	}
	return d.mbStride
}

// predictMean returns the prediction of the mean value of a block, and tells if it is from the block above.
//
// Parameters:
//   - n: the number of the block.
func (d *decoder) predictMean(n int) (mean int, isAbove bool) {
	at, step := d.at[n], d.stepOf(n)
	left, corner, above := int(d.means[at-1]), int(d.means[at-1-step]), int(d.means[at-step])
	// The blocks of a different slice have the initial value.
	if d.isFirstLine && n != 3 {
		if n != 2 {
			corner, above = 1024, 1024
		}
		if n != 1 && d.x == d.startX {
			corner, left = 1024, 1024
		}
	}
	if d.x == d.startX && d.y == d.startY+1 && (n == 0 || n > 3) {
		corner = 1024
	}
	if horizontal, vertical := left-corner, corner-above; max(horizontal, -horizontal) < max(vertical, -vertical) {
		return above, true
	}
	return left, false
}

// storeMean adds the prediction to a mean value and stores it. It returns the value without its scale.
//
// Parameters:
//   - n: the number of the block.
//   - prediction: the prediction.
//   - level: the difference to the prediction.
func (d *mpeg4) storeMean(n, prediction, level int) int {
	scale := d.meanScale(n)
	level += divideMean(prediction, scale)
	v := level * scale
	if v < 0 {
		v = 0
	} else if v > 2047 && d.limitsMeans {
		v = 2047
	}
	d.means[d.at[n]] = int16(v)
	return level
}

// divideMean divides a mean value and rounds the result to the nearest number.
//
// Parameters:
//   - v: the value.
//   - scale: the divisor.
func divideMean(v, scale int) int {
	if v += scale >> 1; v < 0 {
		// Only damaged streams have such a value. FFmpeg multiplies with this number instead of a division.
		return int(int64(v) * int64((1<<32+scale-1)/scale) >> 32)
	}
	return v / scale
}

// readMean reads the mean value of a block. The value is negative if it is damaged.
//
// Parameters:
//   - n: the number of the block.
func (d *mpeg4) readMean(n int) (mean int, isAbove bool) {
	r := &d.r
	size := int(r.VLC(meanSizes()[n>>2]))
	if size < 0 {
		return -1, false
	}
	level := 0
	if size > 0 {
		level = mpeg4video.ReadDifference(r, size)
	}
	if size > 8 {
		r.Skip(1)
	}
	prediction, isAbove := d.predictMean(n)
	return d.storeMean(n, prediction, level), isAbove
}

// predictAC adds the prediction to the first row or column of an intra block, and stores the levels of both.
//
// Parameters:
//   - b: the levels.
//   - n: the number of the block.
//   - isAbove: the prediction is from the block above, and not from that to the left.
func (d *decoder) predictAC(b *blocks.Block, n int, isAbove bool) {
	at := d.at[n]
	if d.predictsAC {
		from, mb, isNear, step, first := at-1, d.mb-1, d.x == 0 || n == 1 || n == 3, 8, 0
		if isAbove {
			from, mb, isNear, step, first = at-d.stepOf(n), d.mb-d.mbWidth, d.y == 0 || n == 2 || n == 3, 1, 8
		}
		quantizer := d.quantizer
		if !isNear {
			quantizer = int(d.current.quantizers[mb])
		}
		for i, v := range d.edges[from][first:][:8] {
			if i == 0 {
				continue
			}
			if quantizer != d.quantizer {
				v = int16(divideRounded(int(v)*quantizer, d.quantizer))
			}
			b[i*step] += v
		}
	}
	edges := &d.edges[at]
	for i := 1; i < 8; i++ {
		edges[i], edges[8+i] = b[8*i], b[i]
	}
}

// readCoefficients reads a block. The result is false if it is damaged.
//
// Parameters:
//   - n: the number of the block.
//   - isCoded: the block has coefficients.
func (d *mpeg4) readCoefficients(n int, isCoded bool) bool {
	b := &d.blocks[n]
	if d.intra {
		return d.readIntraBlock(b, n, isCoded)
	}
	if !isCoded {
		d.last[n] = -1
		return true
	}
	multiplier, offset := 2*d.quantizer, (d.quantizer-1)|1
	if d.headers.HasMatrices {
		multiplier, offset = 1, 0
	}
	order := &mpegtables.ZigzagOrder
	if d.headers.AlternateScan {
		order = &mpegtables.AlternateOrder
	}
	at, ok := d.readLevels(d.reads[0], order, b, -1, multiplier, offset)
	if d.headers.HasMatrices {
		d.scaleInter(b)
		at = 63
	}
	d.last[n] = at
	return ok
}

// readIntraBlock reads an intra block. The result is false if it is damaged.
//
// Parameters:
//   - b: gets the coefficients.
//   - n, isCoded: refer to [mpeg4.readCoefficients].
func (d *mpeg4) readIntraBlock(b *blocks.Block, n int, isCoded bool) bool {
	var prediction int
	var isAbove bool
	at := 0
	switch {
	case !d.hasMeanCodes:
		at = -1
		prediction, isAbove = d.predictMean(n)
	case d.isParted:
		// The first part of the slice has the mean value.
		b[0] = int16(divideMean(int(d.means[d.at[n]]), d.meanScale(n)))
		isAbove = d.directions[d.mb]<<n&32 != 0
	default:
		mean, above := d.readMean(n)
		if mean < 0 {
			return false
		}
		b[0], isAbove = int16(mean), above
	}
	if isCoded {
		order := &mpegtables.ZigzagOrder
		if d.headers.AlternateScan || d.predictsAC && !isAbove {
			order = &mpegtables.AlternateOrder
		} else if d.predictsAC {
			order = &mpegtables.HorizontalOrder
		}
		var ok bool
		if at, ok = d.readLevels(d.reads[1], order, b, at, 1, 0); !ok {
			return false
		}
	}
	if !d.hasMeanCodes {
		b[0] = int16(d.storeMean(n, prediction, int(b[0])))
		at = max(at, 0)
	}
	d.predictAC(b, n, isAbove)
	if d.predictsAC {
		at = 63
	}
	d.last[n] = at
	d.scaleIntra(b, n)
	return true
}

// scaleIntra changes the levels of an intra block to coefficients.
//
// Parameters:
//   - b: the block.
//   - n: the number of the block.
func (d *mpeg4) scaleIntra(b *blocks.Block, n int) {
	if !d.headers.HasMatrices {
		d.decoder.scaleIntra(b, n)
		return
	}
	b[0] *= int16(d.meanScale(n))
	if d.last[n] == 0 {
		return
	}
	multiplier := int32(2 * d.quantizer)
	for i, v := range b[1:] {
		if v != 0 {
			b[1+i] = int16(int32(v) * multiplier * int32(d.headers.Intra[1+i]) / 16)
		}
	}
}

// scaleIntra changes the levels of an intra block to coefficients without a matrix.
//
// Parameters:
//   - b: the block.
//   - n: the number of the block.
func (d *decoder) scaleIntra(b *blocks.Block, n int) {
	b[0] *= int16(d.meanScale(n))
	if d.last[n] == 0 {
		return
	}
	multiplier, offset := int32(2*d.quantizer), int32(d.quantizer-1)|1
	for i, v := range b[1:] {
		if v > 0 {
			b[1+i] = int16(int32(v)*multiplier + offset)
		} else if v < 0 {
			b[1+i] = int16(int32(v)*multiplier - offset)
		}
	}
}

// scaleInter changes the levels of an inter block to coefficients with the matrix. The last coefficient makes the sum odd, thus the
// inverse transforms of different programs have the same rounding.
//
// Parameters:
//   - b: the block.
func (d *mpeg4) scaleInter(b *blocks.Block) {
	multiplier, sum := int32(2*d.quantizer), int32(-1)
	for i, v := range b {
		if v == 0 {
			continue
		}
		level := 2*int32(v) + 1
		if v < 0 {
			level = 2*int32(v) - 1
		}
		level = level * multiplier * int32(d.headers.Inter[i]) / 32
		b[i] = int16(level)
		sum += level
	}
	b[63] ^= int16(sum & 1)
}

// readLevels reads the codes of a block. It returns the position of the last coefficient, and false if the block is damaged.
//
// Parameters:
//   - table: the codes.
//   - order: the position of each coefficient.
//   - b: gets the coefficients.
//   - at: the position of the last coefficient before the codes.
//   - multiplier, offset: refer to [scale].
func (d *mpeg4) readLevels(table *runTable, order *[64]uint8, b *blocks.Block, at, multiplier, offset int) (int, bool) {
	r := &d.r
	for {
		code := int(r.VLC(table.VLC))
		if code < 0 {
			return at, false
		}
		run, level := code&(lastRun|runMask), code>>levelShift
		if level != 0 {
			if level = level*multiplier + offset; r.Flag() {
				level = -level
			}
		} else {
			var ok bool
			if d.isParted && d.headers.IsReversible {
				run, level, ok = readReversibleEscape(r, multiplier, offset)
			} else {
				run, level, ok = d.readLongLevel(table, multiplier, offset)
			}
			if !ok {
				return at, false
			}
		}
		if at += run & runMask; run&lastRun != 0 {
			if at > 63 {
				return at, false
			}
			b[order[at]] = int16(level)
			return at, true
		}
		if at > 62 { // A last coefficient must come.
			return at, false
		}
		b[order[at]] = int16(level)
	}
}

// readLongLevel reads the zeros and the coefficient after the escape code. The zeros have the format of a [runTable]. The result
// is false if the code is damaged.
//
// Parameters: refer to [mpeg4.readLevels].
func (d *mpeg4) readLongLevel(table *runTable, multiplier, offset int) (run, level int, ok bool) {
	r := &d.r
	kind := r.Peek(2)
	if kind == 3 {
		return d.readFullLevel(multiplier, offset)
	}
	// The code of a smaller number comes after the bits for the kind.
	r.Skip(1 + int(kind>>1))
	code := int(r.VLC(table.VLC))
	run, level = code&(lastRun|runMask), code>>levelShift
	if level <= 0 {
		return 0, 0, false
	}
	last := run >> 7
	if kind == 2 {
		run += int(table.mostRun[last][level]) + 1
	} else {
		level += int(table.mostLevel[last][run&runMask-1])
	}
	if level = level*multiplier + offset; r.Flag() {
		level = -level
	}
	return run, level, true
}

// readFullLevel reads the zeros and the coefficient if both have a fixed size.
//
// Parameters:
//   - multiplier, offset: refer to [scale].
func (d *mpeg4) readFullLevel(multiplier, offset int) (run, level int, ok bool) {
	r := &d.r
	r.Skip(2)
	run = escapedRun(r.Bits(7))
	if !r.Flag() {
		return 0, 0, false
	}
	level = int(r.Signed(12))
	if !r.Flag() {
		return 0, 0, false
	}
	if level > 0 {
		level = level*multiplier + offset
	} else {
		level = level*multiplier - offset
	}
	return run, min(max(level, -2048), 2047), true
}

// readReversibleEscape is [mpeg4.readLongLevel] for the codes that a decoder can also read backward.
//
// Parameters:
//   - r: the bitstream.
//   - multiplier, offset: refer to [scale].
func readReversibleEscape(r *bitio.Reader, multiplier, offset int) (run, level int, ok bool) {
	const endCode = 0x10
	hasFirst := r.Flag()
	run = escapedRun(r.Bits(7))
	hasSecond := r.Flag()
	level = int(r.Bits(11))
	if !hasFirst || !hasSecond || r.Bits(5) != endCode {
		return 0, 0, false
	}
	if level = level*multiplier + offset; r.Flag() {
		level = -level
	}
	return run, level, true
}
