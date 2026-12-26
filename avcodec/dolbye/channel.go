// Dolby E decoder
// Copyright (C) 2017 foo86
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

// Ported to Go from libavcodec/dolby_e.c in FFmpeg 9.1.

package dolbye

import (
	"math"
	"sync"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	maxExponents    = 50   // The maximum number of exponents in a block.
	maxBlocks       = 8    // The maximum number of blocks for a channel in a half of a frame.
	maxCoefficients = 1024 // The maximum number of coefficients for a channel in a half of a frame.
	halfSamples     = frameSamples / 2
	overlapSamples  = 256 // The number of samples that two halves have in common.

	minCoefficients = 800 // A packet can be too short if it has this number of coefficients.
)

// phase tells which part of the output of a transform a block needs.
type phase int

const (
	secondHalf phase = iota // The block is the first one: its first half is outside the frame.
	full
	firstHalf // The block is the last one: its second half is outside the frame.
)

// layout describes a block. The offsets in the transform, in the window and in the output are numbers of samples.
type layout struct {
	widths       []uint8 // The number of coefficients for each exponent.
	split        int     // The number of exponents that use the first base value.
	size         int     // The index in transformSizes.
	phase        phase
	length       int // The number of samples.
	outOffset    int
	windowOffset int
	offset       int // The first sample in the output of the transform.
}

// transformSizes contains the number of coefficients in a block.
var transformSizes = [3]int{128, 256, 1024}

// layouts contains the blocks for each half of the frame and each block type: one long block, 8 short blocks, 7 blocks of which
// one is between a long block and a short block, or one long block for the channel with the low frequencies.
var layouts = [2][4][]layout{
	{
		{{longWidths[:], 27, 2, secondHalf, 1152, 0, 1408, 0}},
		{
			{shortWidths[:], 12, 0, secondHalf, 192, 0, 256, 0},
			{shortWidths[:], 12, 0, full, 256, 64, 448, 0},
			{shortWidths[:], 12, 0, full, 256, 192, 704, 0},
			{shortWidths[:], 12, 0, full, 256, 320, 0, 0},
			{shortWidths[:], 12, 0, full, 256, 448, 0, 0},
			{shortWidths[:], 12, 0, full, 256, 576, 0, 0},
			{shortWidths[:], 12, 0, full, 256, 704, 0, 0},
			{shortWidths[:], 12, 0, full, 256, 832, 0, 0},
		},
		{
			{shortWidths[:], 12, 0, secondHalf, 192, 0, 256, 0},
			{shortWidths[:], 12, 0, full, 256, 64, 448, 0},
			{shortWidths[:], 12, 0, full, 256, 192, 704, 0},
			{shortWidths[:], 12, 0, full, 256, 320, 0, 0},
			{shortWidths[:], 12, 0, full, 256, 448, 0, 0},
			{shortWidths[:], 12, 0, full, 256, 576, 0, 0},
			{bridgeWidths[:], 19, 1, full, 448, 704, 960, 64},
		},
		{{longWidths[:21], 21, 2, secondHalf, 1152, 0, 1408, 0}},
	},
	{
		{{longWidths[:], 27, 2, firstHalf, 1152, 0, 1408, 896}},
		{
			{shortWidths[:], 12, 0, full, 256, 64, 0, 0},
			{shortWidths[:], 12, 0, full, 256, 192, 0, 0},
			{shortWidths[:], 12, 0, full, 256, 320, 0, 0},
			{shortWidths[:], 12, 0, full, 256, 448, 0, 0},
			{shortWidths[:], 12, 0, full, 256, 576, 0, 0},
			{shortWidths[:], 12, 0, full, 256, 704, 3008, 0},
			{shortWidths[:], 12, 0, full, 256, 832, 2752, 0},
			{shortWidths[:], 12, 0, firstHalf, 192, 960, 2560, 64},
		},
		{
			{bridgeWidths[:], 19, 1, full, 448, 0, 3264, 0},
			{shortWidths[:], 12, 0, full, 256, 320, 0, 0},
			{shortWidths[:], 12, 0, full, 256, 448, 0, 0},
			{shortWidths[:], 12, 0, full, 256, 576, 0, 0},
			{shortWidths[:], 12, 0, full, 256, 704, 3008, 0},
			{shortWidths[:], 12, 0, full, 256, 832, 2752, 0},
			{shortWidths[:], 12, 0, firstHalf, 192, 960, 2560, 64},
		},
		{{longWidths[:21], 21, 2, firstHalf, 1152, 0, 1408, 896}},
	},
}

// lowFrequencyType is the block type of the channel with the low frequencies. No other channel can have it.
const lowFrequencyType = 3

// tables contains the values that the decoder calculates one time.
type tables struct {
	windows [3712]float32 // The windows of all blocks.
	powers  [50]float32   // The factor for each exponent. Two steps are one bit.
	gains   [1024]float32 // The factor for each gain code.
	scales  [17][4]float32
	// A large coefficient has the value v * escapeScales + escapeOffsets, for each number of bits and each gain code.
	escapeScales, escapeOffsets [17][4]float32
}

// newTables calculates the tables.
var newTables = sync.OnceValue(func() *tables {
	t := new(tables)
	for i := range t.powers {
		t.powers[i] = 1 / float32(int(1)<<(i/2))
		if i&1 != 0 {
			t.powers[i] = float32(math.Sqrt2 / 2 / float64(int(1)<<(i/2)))
		}
	}
	for i := 1; i < len(t.gains); i++ {
		t.gains[i] = libm.Exp232(float32(i-960) / 64)
	}
	t.makeScales()
	t.makeWindows()
	return t
})

// makeScales calculates the factors for the coefficients.
func (t *tables) makeScales() {
	for i := 1; i <= 16; i++ {
		t.scales[i][0] = 1 / float32(int(1)<<(i-1))
		t.escapeScales[i] = [4]float32{0, t.scales[i][0] * 0.5, t.scales[i][0] * 0.75, t.scales[i][0] * 0.875}
		if i > 1 {
			limit := float32(int(1)<<i - 1)
			t.scales[i][1], t.scales[i][2], t.scales[i][3] = 1/limit, 0.5/limit, 0.25/limit
		}
		for j := 1; j < 4; j++ {
			t.escapeOffsets[i][j] = 1/float32(int(1)<<i) + 1/float32(int(1)<<j) - 1/float32(int(1)<<(i+j))
		}
	}
	const limit = 1 << 15
	t.scales[16][1], t.scales[16][2], t.scales[16][3] = 0.5/limit, 0.75/limit, 0.875/limit
	t.escapeOffsets[1][3] = 0.6875
}

// makeWindows calculates the windows. The windows of the second half of the frame are those of the first half in the opposite
// direction.
func (t *tables) makeWindows() {
	w := t.windows[:]
	// reversed copies samples in the opposite direction.
	reversed := func(dst, src, count int) {
		for i := range count {
			w[dst+i] = w[src+count-1-i]
		}
	}
	// ones fills a part of a window whose value is 1.
	ones := func(start, count int) {
		for i := range count {
			w[start+i] = 1
		}
	}
	audiodsp.KBDWindow(w[:128], 3) // The window of a short block.
	reversed(128, 0, 128)
	copy(w[256:], startWindow[:])
	copy(w[448:], shortWindow2[:])
	reversed(640, 0, 64)
	copy(w[704:], shortWindow3[:])
	copy(w[768:960], w[64:])
	copy(w[960:1088], w) // The window of the block between a short block and a long block.
	ones(1088, 64)
	audiodsp.KBDWindow(w[1408:1664], 3) // The window of a long block.
	ones(1664, 640)
	reversed(2304, 1408, 256)
	reversed(1152, 1408, 256)
	reversed(2560, 256, 192)
	reversed(2752, 448, 256)
	reversed(3008, 704, 256)
	reversed(3264, 960, 448)
}

// block is a block of coefficients that has its own exponents.
type block struct {
	*layout
	count      int // The number of exponents in the packet.
	exponents  [maxExponents]uint8
	allocation [maxExponents]uint8
	gains      [maxExponents]uint8
}

// channel contains the data of a channel for a half of a frame.
type channel struct {
	blocks       []block
	memory       [maxBlocks]block
	coefficients [maxCoefficients]float32
}

// read reads a channel. The function returns an error if the data is not correct.
//
// Parameters:
//   - r: the data of the channel.
//   - t: the tables.
//   - half: the half of the frame.
//   - rateCode: the code of the frame rate.
//   - isLow: true for the channel with the low frequencies.
func (c *channel) read(r *part, t *tables, half, rateCode int, isLow bool) error {
	kind, removed := lowFrequencyType, 0
	if !isLow {
		kind, removed = int(r.Bits(2)), int(r.Bits(3))
		if kind == lowFrequencyType {
			return avutil.ErrInvalidData
		}
	}
	c.blocks = c.memory[:len(layouts[half][kind])]
	for i := range c.blocks {
		b := &c.blocks[i]
		b.layout = &layouts[half][kind][i]
		b.count = len(b.widths) - removed
	}
	var isNew [maxBlocks]bool
	for i := range c.blocks {
		b := &c.blocks[i]
		isNew[i] = i == 0 || b.count != c.blocks[i-1].count || r.Flag()
		if isNew[i] {
			b.readExponents(r)
		} else {
			b.exponents = c.blocks[i-1].exponents
		}
	}
	if err := c.readAllocation(r, &isNew, rateCode); err != nil {
		return err
	}
	if !c.readGains(r) {
		return avutil.ErrInvalidData
	}
	c.readCoefficients(r, t)
	if r.left() < 0 {
		return avutil.ErrInvalidData
	}
	return nil
}

// readExponents reads the exponents. Each one is the sum of a base value and a number of 5 bits.
//
// Parameters:
//   - r: the data of the channel.
func (b *block) readExponents(r *part) {
	bases := [2]uint8{uint8(r.Bits(2)) * 6}
	if b.split < len(b.widths) {
		bases[1] = uint8(r.Bits(2)) * 6
	}
	for i := range b.exponents[:b.count] {
		base := bases[0]
		if i >= b.split {
			base = bases[1]
		}
		b.exponents[i] = base + uint8(r.Bits(5))
	}
}

// readAllocation reads the parameters of the bit allocation and calculates it.
//
// Parameters:
//   - r: the data of the channel.
//   - isNew: tells which blocks have new exponents. The function changes it.
//   - rateCode: the code of the frame rate.
func (c *channel) readAllocation(r *part, isNew *[maxBlocks]bool, rateCode int) error {
	var parameters [maxBlocks]maskParameters
	for i := range c.blocks {
		if i == 0 || r.Flag() {
			parameters[i] = maskParameters{int(r.Bits(2)), int(r.Bits(3)), int(r.Bits(1))}
			isNew[i] = true
		} else {
			parameters[i] = parameters[i-1]
		}
	}
	if r.Flag() {
		return avutil.ErrUnsupported // The packet changes the allocation. FFmpeg does not have this function.
	}
	offset := int(r.Bits(8))
	for i := range c.blocks {
		b := &c.blocks[i]
		switch {
		case offset == 0:
			b.allocation = [maxExponents]uint8{}
		case isNew[i]:
			b.allocate(rateCode, parameters[i], offset)
		default:
			b.allocation = c.blocks[i-1].allocation
		}
	}
	return nil
}

// readGains reads the gain codes. It returns false if the data is not correct.
//
// Parameters:
//   - r: the data of the channel.
func (c *channel) readGains(r *part) bool {
	for i := range c.blocks {
		b := &c.blocks[i]
		switch {
		case r.Flag():
			start := int(r.Bits(6))
			if start > b.count {
				return false
			}
			clear(b.gains[:start])
			for j := start; j < b.count; j++ {
				b.gains[j] = uint8(r.Bits(2))
			}
		case i > 0 && b.count == c.blocks[i-1].count:
			b.gains = c.blocks[i-1].gains
		default:
			b.gains = [maxExponents]uint8{}
		}
	}
	return true
}

// readCoefficients reads the coefficients.
//
// Parameters:
//   - r: the data of the channel.
//   - t: the tables.
func (c *channel) readCoefficients(r *part, t *tables) {
	clear(c.coefficients[:])
	start := 0 // The first coefficient of the block.
	for i := range c.blocks {
		b := &c.blocks[i]
		position := start
		for j, width := range b.widths[:b.count] {
			out := c.coefficients[position:][:width]
			code, gain := b.allocation[j], b.gains[j]
			size, factor := int(coefficientBits[code][gain]), t.powers[b.exponents[j]]
			scale := float32(t.scales[size][gain] * factor)
			switch {
			case size == 0:
			case gain != 0:
				readLarge(r, out, size, scale, escape{
					bits: int(escapeBits[code][gain]), factor: factor, table: t, gain: int(gain),
				})
			default:
				isLast := i == len(c.blocks)-1 && position >= minCoefficients
				if left := r.left(); isLast && left >= 0 && len(out)*size > left {
					return // The packet is too short. The highest frequencies are zero.
				}
				for k := range out {
					out[k] = float32(r.Signed(size)) * scale
				}
			}
			position += len(out)
		}
		start += transformSizes[b.size]
	}
}

// escape describes the code of the coefficients that are too large for the usual number of bits.
type escape struct {
	bits   int
	gain   int
	factor float32 // The factor for the exponent.
	table  *tables
}

// value calculates a large coefficient.
//
// Parameters:
//   - code: the number in the packet.
func (e *escape) value(code int) float32 {
	scale, offset := e.table.escapeScales[e.bits][e.gain], e.table.escapeOffsets[e.bits][e.gain]
	if code < 0 {
		return (float32(float32(code+1)*scale) - offset) * e.factor
	}
	return (float32(float32(code)*scale) + offset) * e.factor
}

// readLarge reads coefficients of which some can be large. The large ones follow the others.
//
// Parameters:
//   - r: the data of the channel.
//   - out: the coefficients.
//   - size: the number of bits of a coefficient. The lowest value tells that the coefficient is a large one.
//   - scale: the factor for a coefficient.
//   - e: the code of the large coefficients.
func readLarge(r *part, out []float32, size int, scale float32, e escape) {
	var large [100]uint8
	count, mark := 0, -(1 << (size - 1))
	for k := range out {
		v := int(r.Signed(size))
		out[k] = float32(v) * scale
		if v == mark {
			large[count] = uint8(k)
			count++
		}
	}
	for _, k := range large[:count] {
		out[k] = e.value(int(r.Signed(e.bits)))
	}
}
