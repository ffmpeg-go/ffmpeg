// MPEG-4 ALS blocks
// Copyright (c) 2009 Thilo Borgmann <thilo.borgmann _at_ mail.de>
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

// Ported to Go from libavcodec/alsdec.c in FFmpeg 9.1.

package als

import (
	"math/bits"

	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	mostParts       = 8
	tableCodes      = 20 // The number of reflection coefficients that have an entry in a table.
	linearTable     = 3  // The number of the table that tells that the reflection coefficients have 7 bits without a code.
	reflectionBits  = 20 // The number of fraction bits in the reflection coefficients and in the predictors.
	independentCopy = 3  // The number of samples at the start of an independent block that have special codes.
)

// block is a block of a channel. A block has its own predictor.
type block struct {
	start, size   int  // The position in the samples of the decoder and the number of samples.
	other         int  // The position of the block of the other channel in a pair, or -1.
	isIndependent bool // The predictor cannot use samples before the block.

	isConstant   bool
	isDifference bool // The samples are the difference between the channels of the pair.
	canRestore   bool // The predictor changes the samples before the block for a short time.
	hasLongTerm  bool
	shift        int      // The number of low bits that are zero in all samples.
	lag          int      // The distance between a sample and the center of the long-term predictor.
	gains        [5]int32 // The coefficients of the long-term predictor.
	reflections  []int32
	taps         []int32
	order        int // The number of coefficients in the predictor.
}

// rice reads a signed number with a Rice code.
//
// Parameters:
//   - r: the packet.
//   - k: the number of bits after the unary part, from 0 to 32. One of them is the sign.
func rice(r *bitio.Reader, k int) int32 {
	q := uint32(r.Ones(r.Left() - k))
	isPositive := q&1 == 0
	if k == 0 {
		q >>= 1
	} else {
		isPositive = r.Flag()
		q = q<<(k-1) | r.Bits(k-1)
	}
	if isPositive {
		return int32(q)
	}
	return int32(^q)
}

// readBlock reads the parameters and the residual of a block.
//
// Parameters:
//   - r: the packet.
//   - b: the block. Its position, its size and the other channel must be known.
func (d *decoder) readBlock(r *bitio.Reader, b *block) error {
	b.shift = 0
	if r.Left() < 7 || b.size == 0 {
		return audiodec.ErrPacket
	}
	b.isConstant = !r.Flag()
	if b.isConstant {
		d.readConstant(r, b)
		return nil
	}
	b.isDifference = r.Flag()
	codes, err := d.readParts(r, b)
	if err != nil {
		return err
	}
	if r.Flag() {
		b.shift = int(r.Bits(4)) + 1
	}
	b.canRestore = b.isDifference && b.other >= 0 || b.shift > 0
	if err := d.readReflections(r, b); err != nil {
		return err
	}
	if d.config.hasLongTerm {
		if err := d.readLongTerm(r, b); err != nil {
			return err
		}
	}
	return d.readResidual(r, b, codes)
}

// readConstant reads a block whose samples are all equal.
//
// Parameters:
//   - r: the packet.
//   - b: the block.
func (d *decoder) readConstant(r *bitio.Reader, b *block) {
	isZero := !r.Flag()
	b.isDifference = r.Flag()
	r.Skip(5)
	v := int32(0)
	if !isZero {
		size := d.Stream.BitsPerRawSample
		if d.isFloat {
			size = 24
		}
		v = r.Signed(size)
	}
	d.samples[b.start] = v
}

// readParts reads the parameters of the codes for each part of a block. A part has the same number of samples as the others. The
// parameters are the size of the Rice codes. For Gilbert-Moore codes, the 4 low bits are the number of the frequency table.
//
// Parameters:
//   - r: the packet.
//   - b: the block.
func (d *decoder) readParts(r *bitio.Reader, b *block) ([]int, error) {
	parts, size, k, fraction := 1, 4, 0, 0
	if d.gilbertMoore {
		size, k, fraction = 8, 2, 4
	}
	if d.depth > 16 {
		size++
	}
	switch {
	case d.gilbertMoore && d.hasParts:
		parts = 1 << r.Bits(2)
	case d.gilbertMoore || d.hasParts:
		parts = 1 << (2 * r.Bits(1))
	}
	if b.size%parts != 0 {
		return nil, audiodec.ErrPacket
	}
	codes, code := make([]int, 0, mostParts), int(r.Bits(size))
	for i := range parts {
		if i > 0 {
			code = int(uint32(code) + uint32(rice(r, k)))
		}
		if code>>fraction > 32 {
			return nil, audiodec.ErrPacket
		}
		codes = append(codes, code)
	}
	return codes, nil
}

// readReflections reads the reflection coefficients of the predictor.
//
// Parameters:
//   - r: the packet.
//   - b: the block.
func (d *decoder) readReflections(r *bitio.Reader, b *block) error {
	b.order = d.config.order
	if d.isAdaptive && b.order > 0 {
		most := min(max(b.size/8-1, 2), b.order+1)
		if b.order = int(r.Bits(bits.Len(uint(most - 1)))); b.order > d.config.order {
			return audiodec.ErrPacket
		}
	}
	list, rounding := b.reflections[:b.order], int32(1)<<13
	if d.table == linearTable {
		rounding *= 127
		for i := range list {
			list[i] = int32(r.Bits(7)) - 64
		}
	} else {
		for i := range list {
			switch {
			case i < tableCodes:
				entry := reflectionCodes[d.table][i]
				if list[i] = rice(r, int(entry[1])) + int32(entry[0]); list[i] < -64 || list[i] > 63 {
					return audiodec.ErrPacket
				}
			case i < 127:
				list[i] = rice(r, 2) + int32(i&1)
			default:
				list[i] = rice(r, 1)
			}
		}
	}
	for i, v := range list {
		if i < 2 {
			// The first two coefficients are usually near to -1 and 1, where their steps are small.
			list[i] = 32 + (v+64)*(v+65)<<7 - 1<<reflectionBits
			continue
		}
		if d.table == linearTable {
			v += 64
		}
		list[i] = v<<14 + rounding
	}
	if b.order > 1 {
		list[1] = -list[1]
	}
	return nil
}

// readLongTerm reads the parameters of the long-term predictor.
//
// Parameters:
//   - r: the packet.
//   - b: the block.
func (d *decoder) readLongTerm(r *bitio.Reader, b *block) error {
	if b.hasLongTerm = r.Flag(); !b.hasLongTerm {
		return nil
	}
	b.gains[0] = rice(r, 1) * 8
	b.gains[1] = rice(r, 2) * 8
	row, column := r.Ones(4), r.Bits(2)
	if row >= len(centerGains) {
		return audiodec.ErrPacket
	}
	b.gains[2] = centerGains[row][column]
	b.gains[3] = rice(r, 2) * 8
	b.gains[4] = rice(r, 1) * 8
	b.lag = int(r.Bits(d.lagBits)) + max(4, b.order+1)
	return nil
}

// readResidual reads the residual of a block.
//
// Parameters:
//   - r: the packet.
//   - b: the block.
//   - codes: the parameters of the codes for each part.
func (d *decoder) readResidual(r *bitio.Reader, b *block, codes []int) error {
	samples, size, start := d.samples[b.start:][:b.size], b.size/len(codes), 0
	if b.isIndependent {
		if start = min(b.order, independentCopy); size <= start {
			return audiodec.ErrPacket
		}
		k, most := codes[0], 15
		if d.gilbertMoore {
			k >>= 4
		}
		if d.depth > 16 {
			most = 31
		}
		for i, k := range []int{d.Stream.BitsPerRawSample - 4, min(k+3, most), min(k+1, most)}[:start] {
			samples[i] = rice(r, k)
		}
	}
	if d.gilbertMoore {
		return readGilbertMoore(r, samples, codes, start)
	}
	for i, code := range codes {
		readRice(r, samples[i*size+start:(i+1)*size], code)
		start = 0
	}
	return nil
}

// readRice reads values with Rice codes.
//
// Parameters:
//   - r: the packet.
//   - dst: the function fills it.
//   - k: refer to rice.
func readRice(r *bitio.Reader, dst []int32, k int) {
	reader := *r
	for i := range dst {
		dst[i] = rice(&reader, k)
	}
	*r = reader
}

// readGilbertMoore reads a residual whose most significant bits have Gilbert-Moore codes. The other bits have no code. Values
// that are not frequent have Rice codes.
//
// Parameters:
//   - r: the packet.
//   - samples: the function fills it.
//   - codes: the parameters of the codes for each part.
//   - start: the number of samples that the function does not change.
func readGilbertMoore(r *bitio.Reader, samples []int32, codes []int, start int) error {
	size := len(samples) / len(codes)
	most := min(max((bits.Len(uint(len(samples)-1))-3)>>1, 0), 5) // The maximum number of bits that have a Gilbert-Moore code.
	g, err := newGilbertMoore(r)
	if err != nil {
		return err
	}
	for i, code := range codes {
		if k := code >> 4; k-most >= 32 {
			return audiodec.ErrPacket
		}
		g.read(samples[max(i*size, start):(i+1)*size], code&15, 5-min(code>>4, most))
	}
	g.end()
	for i, code := range codes {
		k, table := code>>4, code&15
		low, high := max(k-most, 0), min(k, most)
		escape, limit := int32(escapes[table][5-high]), int32(2)
		if table > 2 {
			limit++
		}
		if table > 10 {
			limit++
		}
		limit <<= high
		part := samples[max(i*size, start) : (i+1)*size]
		for j, v := range part {
			if v == escape {
				if v = rice(r, k); v >= 0 {
					v += limit << low
				} else {
					v -= (limit - 1) << low
				}
				part[j] = v
				continue
			}
			if v > escape {
				v--
			}
			if v&1 != 0 {
				v = -v
			}
			part[j] = v>>1<<low | int32(r.Bits(low))
		}
	}
	return nil
}

// predict changes the residual of a block to samples.
//
// Parameters:
//   - b: the block.
func (d *decoder) predict(b *block) {
	samples := d.samples[b.start:][:b.size]
	if b.isConstant {
		for i := range samples {
			samples[i] = samples[0]
		}
		return
	}
	if b.hasLongTerm {
		b.predictLongTerm(samples)
	}
	order, start := b.order, 0
	history := d.samples[b.start-d.config.order : b.start]
	if b.isIndependent {
		// The number of coefficients increases until there are sufficient samples.
		for ; start < min(order, b.size); start++ {
			sum := int64(1) << (reflectionBits - 1)
			for i, tap := range b.taps[:start] {
				sum += int64(tap) * int64(samples[start-1-i])
			}
			samples[start] -= int32(sum >> reflectionBits)
			b.addTap(start)
		}
	} else {
		for i := range order {
			b.addTap(i)
		}
		if b.canRestore {
			copy(d.previous, history)
		}
		d.prepare(b, history)
	}
	taps := d.taps[:order]
	for i := range taps {
		taps[i] = b.taps[order-1-i]
	}
	if order > 0 {
		all := d.samples[b.start-order : b.start+b.size]
		for i := start; i < b.size; i++ {
			all[i+order] -= int32((audiodsp.WideProduct.Best(taps, all[i:]) + 1<<(reflectionBits-1)) >> reflectionBits)
		}
	}
	if b.canRestore {
		// An independent block did not change the samples, but FFmpeg uses the last copy for it also.
		copy(history, d.previous)
	}
	if b.shift > 0 {
		for i := range samples {
			samples[i] <<= b.shift
		}
	}
}

// prepare changes the samples before a block to the same type as the samples of the block.
//
// Parameters:
//   - b: the block.
//   - history: the samples before the block.
func (d *decoder) prepare(b *block, history []int32) {
	if b.isDifference && b.other >= 0 {
		other := d.samples[b.other-len(history) : b.other]
		isSecond := b.other < b.start
		for i, v := range other {
			if history[i] = v - history[i]; isSecond {
				history[i] = -history[i]
			}
		}
	}
	if b.shift > 0 {
		for i := range history {
			history[i] >>= b.shift
		}
	}
}

// predictLongTerm adds the long-term predictor to the residual.
//
// Parameters:
//   - samples: the residual.
func (b *block) predictLongTerm(samples []int32) {
	for i := max(b.lag-2, 0); i < len(samples); i++ {
		sum := int64(1) << 6
		for j, gain := range b.gains {
			if position := i - b.lag - 2 + j; position >= 0 {
				sum += int64(gain) * int64(samples[position])
			}
		}
		samples[i] += int32(sum >> 7)
	}
}

// addTap adds the next reflection coefficient to the coefficients of the predictor.
//
// Parameters:
//   - n: the number of the coefficient.
func (b *block) addTap(n int) {
	k, taps := int64(b.reflections[n]), b.taps[:n]
	const round = 1 << (reflectionBits - 1)
	for i, j := 0, n-1; i <= j; i, j = i+1, j-1 {
		first, second := taps[i], taps[j]
		taps[j] = second + int32((k*int64(first)+round)>>reflectionBits)
		taps[i] = first + int32((k*int64(second)+round)>>reflectionBits)
	}
	b.taps[n] = int32(k)
}
