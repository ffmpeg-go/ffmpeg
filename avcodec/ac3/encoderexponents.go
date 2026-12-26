// Exponents and rematrixing in the AC-3 and E-AC-3 encoders
// Copyright (c) 2000 Fabrice Bellard
// Copyright (c) 2006-2011 Justin Ruggles <justin.ruggles@gmail.com>
// Copyright (c) 2006-2010 Prakash Punnoor <prakash@punnoor.de>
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

// Ported to Go from libavcodec/ac3enc.c, libavcodec/eac3enc.c and libavcodec/ac3dsp.c in FFmpeg 9.1.

package ac3

// These are the strategies for the exponents of a channel in a block. One exponent is for 1, 2 or 4 frequencies.
const (
	reuse uint8 = iota // The block uses the exponents of the last block.
	fine
	middle
	coarse
)

// maxGroups is the largest number of groups of exponents in a channel.
const maxGroups = blockSize / 3

// encoderChannel contains the data of one channel. The first index of most fields is the block.
type encoderChannel struct {
	start, end   int // The limits of the frequencies.
	coefficients [maxBlocks][blockSize]int32
	exponents    [maxBlocks][blockSize]uint8
	strategies   [maxBlocks]uint8
	origins      [maxBlocks]uint8 // The block from which each block gets its exponents.
	frameCode    uint8            // The code of all strategies in E-AC-3.

	groups [maxBlocks][maxGroups + 1]uint8 // The exponents in the form for the stream.
	levels [maxBlocks]levels
	masks  [maxBlocks][criticalBands]int16

	// pointers contains the bit allocation pointers. There are two of them, because the encoder keeps the best result while it
	// calculates the next one.
	pointers [2][maxBlocks][blockSize]uint8
}

// exponentsFrom returns the exponents of a block, with the absolute exponent as the first element. For the coupling channel,
// this element comes before the first frequency.
//
// Parameters:
//   - block: the block.
func (c *encoderChannel) exponentsFrom(block int) []uint8 {
	if c.start > 0 {
		return c.exponents[block][c.start-1:]
	}
	return c.exponents[block][:]
}

// groupCount returns the number of groups of exponents. A group has three of them.
//
// Parameters:
//   - strategy: the strategy, which is not reuse.
func (c *encoderChannel) groupCount(strategy uint8) int {
	size, n := 3<<(strategy-1), c.end-c.start
	if c.start > 0 {
		return n / size
	}
	return (n + size - 4) / size
}

// applyRematrixing replaces the two channels with their sum and their difference in the selected bands.
func (e *encoder) applyRematrixing() {
	if !e.usesRematrixing {
		return
	}
	end := e.channels[1].end
	for block := range e.blockCount {
		left, right := &e.channels[1].coefficients[block], &e.channels[2].coefficients[block]
		for band, isUsed := range e.blocks[block].rematrix[:e.rematrixCount] {
			if !isUsed {
				continue
			}
			for i := int(rematrixBands[band]); i < min(int(rematrixBands[band+1]), end); i++ {
				l, r := left[i], right[i]
				left[i], right[i] = (l+r)>>1, (l-r)>>1
			}
		}
	}
}

// calculateExponents calculates the exponents of all channels and the best way to store them.
func (e *encoder) calculateExponents() {
	for i := e.firstChannel(); i <= e.count; i++ {
		c := &e.channels[i]
		for block := range e.blockCount {
			extractExponents.Best(c.exponents[block][:], c.coefficients[block][:])
		}
		if i > e.full {
			// The low-frequency channel has very few exponents.
			c.strategies = [maxBlocks]uint8{fine}
		} else {
			c.selectStrategies(e.blockCount, int(e.blockCountCode))
		}
		c.encodeExponents(e.blockCount)
	}
	e.usesFrameCodes = e.isEnhanced && e.blockCount == maxBlocks
	for i := e.firstChannel(); i <= e.full && e.usesFrameCodes; i++ {
		c := &e.channels[i]
		c.frameCode, e.usesFrameCodes = frameCodes[c.strategies]
	}
}

// frameCodes is the inverse of frameStrategies.
var frameCodes = func() map[[maxBlocks]uint8]uint8 {
	codes := map[[maxBlocks]uint8]uint8{}
	for code, strategies := range frameStrategies {
		codes[strategies] = uint8(code)
	}
	return codes
}()

// selectStrategies selects the strategy for each block. A block uses the last exponents again if they are almost equal. If the
// exponents change frequently, the encoder sends fewer of them.
//
// Parameters:
//   - blockCount: the number of blocks.
//   - blockCountCode: the code of this number.
func (c *encoderChannel) selectStrategies(blockCount, blockCountCode int) {
	limit := 500 // This is the largest difference for the same exponents.
	if c.start > 0 {
		limit = limit * (c.end - c.start) / blockSize
	}
	for block := 0; block < blockCount; {
		next := block + 1
		for next < blockCount && difference.Best(&c.exponents[next], &c.exponents[next-1]) <= limit {
			c.strategies[next] = reuse
			next++
		}
		c.strategies[block] = strategyForUses[blockCountCode][next-block-1]
		block = next
	}
}

// encodeExponents changes the exponents to those that the decoder calculates, and puts them in groups.
//
// Parameters:
//   - blockCount: the number of blocks.
func (c *encoderChannel) encodeExponents(blockCount int) {
	for block := 0; block < blockCount; {
		c.origins[block] = uint8(block)
		next := block + 1
		for ; next < blockCount && c.strategies[next] == reuse; next++ {
			c.origins[next] = uint8(block)
			minimum.Best(&c.exponents[block], &c.exponents[next])
		}
		c.limitExponents(block)
		c.groupExponents(block)
		block = next
	}
}

// limitExponents gives each group of frequencies its smallest exponent, and decreases the exponents until the difference
// between two adjacent groups is 2 or less.
//
// Parameters:
//   - block: the block.
func (c *encoderChannel) limitExponents(block int) {
	e, strategy := c.exponentsFrom(block), c.strategies[block]
	n := 3 * c.groupCount(strategy)
	switch strategy {
	case middle:
		for i := 1; i <= n; i++ {
			e[i] = min(e[2*i-1], e[2*i])
		}
	case coarse:
		for i := 1; i <= n; i++ {
			e[i] = min(e[4*i-3], e[4*i-2], e[4*i-1], e[4*i])
		}
	}
	s := e
	if c.start > 0 {
		// As in FFmpeg, the exponent after the last one also has an effect in the coupling channel.
		s = e[1:]
	} else {
		e[0] = min(e[0], 15) // The absolute exponent has 4 bits.
	}
	for i := 1; i <= n; i++ {
		s[i] = min(s[i], s[i-1]+2)
	}
	for i := n - 1; i >= 0; i-- {
		s[i] = min(s[i], s[i+1]+2)
	}
	if c.start > 0 {
		e[0] = e[1] &^ 1 // The stream does not contain the lowest bit.
	}
	switch strategy {
	case middle:
		for i := n; i > 0; i-- {
			e[2*i-1], e[2*i] = e[i], e[i]
		}
	case coarse:
		for i := n; i > 0; i-- {
			v := e[i]
			e[4*i-3], e[4*i-2], e[4*i-1], e[4*i] = v, v, v, v
		}
	}
}

// groupExponents makes the numbers for the stream. The first one is the absolute exponent. Each of the other numbers contains
// three differences.
//
// Parameters:
//   - block: the block.
func (c *encoderChannel) groupExponents(block int) {
	e, strategy, groups := c.exponentsFrom(block), c.strategies[block], &c.groups[block]
	size := 1 << (strategy - 1)
	last, next := e[0], 1
	groups[0] = last
	for i := range c.groupCount(strategy) {
		code := uint8(0)
		for range 3 {
			v := e[next]
			code = code*5 + v - last + 2
			last = v
			next += size
		}
		groups[i+1] = code
	}
}
