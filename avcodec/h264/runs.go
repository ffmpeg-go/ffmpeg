// Decoding of variable-length codes (CAVLC) for H.264
// Copyright (c) 2003 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/h264_cavlc.c in FFmpeg 9.1.

package h264

import (
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These tables change the number in the stream to the parts of a macroblock that contain coefficients.
var (
	intraCoded = [48]uint8{
		47, 31, 15, 0, 23, 27, 29, 30, 7, 11, 13, 14, 39, 43, 45, 46,
		16, 3, 5, 10, 12, 19, 21, 26, 28, 35, 37, 42, 44, 1, 2, 4,
		8, 17, 18, 20, 24, 6, 9, 22, 25, 32, 33, 34, 36, 40, 38, 41,
	}
	interCoded = [48]uint8{
		0, 16, 1, 2, 4, 8, 32, 3, 5, 10, 12, 15, 47, 7, 11, 13,
		14, 6, 9, 31, 35, 37, 42, 44, 33, 34, 36, 40, 39, 43, 45, 46,
		17, 18, 20, 24, 19, 21, 26, 28, 23, 27, 29, 30, 22, 25, 38, 41,
	}
	intraCodedLuma = [16]uint8{15, 0, 7, 11, 13, 14, 3, 5, 10, 12, 1, 2, 4, 8, 6, 9}
	interCodedLuma = [16]uint8{0, 1, 2, 4, 8, 3, 5, 10, 12, 15, 7, 11, 13, 14, 6, 9}
)

// codeTables makes one table for each row.
//
// Parameters:
//   - size: the number of bits for the first step of a search.
//   - lengths: the length of each code.
//   - values: the bits of each code.
func codeTables(size int, lengths, values [][]uint8) []*bitio.VLC {
	tables := make([]*bitio.VLC, len(lengths))
	for i := range lengths {
		tables[i] = bitio.MustVLC(size, bitio.Codes(lengths[i], values[i]))
	}
	return tables
}

var (
	tokenCodes       = codeTables(8, tokenLengths, tokenBits)
	chromaTokenCodes = codeTables(8, chromaTokenLengths, chromaTokenBits)[0]
	tallTokenCodes   = codeTables(13, tallTokenLengths, tallTokenBits)[0]
	zerosCodes       = codeTables(9, zerosLengths, zerosBits)
	chromaZerosCodes = codeTables(3, chromaZerosLengths, chromaZerosBits)
	tallZerosCodes   = codeTables(5, tallZerosLengths, tallZerosBits)
	runCodes         = codeTables(6, runLengths, runBits)
)

// tokenTable selects the table for the number of coefficients from the mean number in the neighbors.
var tokenTable = [32]uint8{0, 0, 1, 1, 2, 2, 2, 2, 3, 3, 3, 3, 3, 3, 3, 3, 3}

const (
	levelBits   = 8   // The number of bits that levelTable uses.
	levelEscape = 100 // An entry from this value has only the number of zeros at the start of the code.
)

// levelEntry is a level or the start of a level.
type levelEntry struct{ value, length int8 }

// levelTable has the short codes for the levels. The first index is the number of bits after the unary part of the code.
var levelTable = func() (table [7][1 << levelBits]levelEntry) {
	for size := range table {
		for i := range table[size] {
			zeros := levelBits - bits.Len(uint(i))
			entry := levelEntry{levelBits + levelEscape, levelBits}
			if zeros+1+size <= levelBits {
				code := zeros<<size + i>>(bits.Len(uint(i))-1-size) - 1<<size
				entry = levelEntry{int8(signedLevel(int32(code))), int8(zeros + 1 + size)}
			} else if zeros+1 <= levelBits {
				entry = levelEntry{int8(zeros + levelEscape), int8(zeros + 1)}
			}
			table[size][i] = entry
		}
	}
	return table
}()

// signedLevel changes a code to a level: 1, -1, 2, -2, and so on.
//
// Parameters:
//   - code: the code.
func signedLevel(code int32) int32 {
	mask := -(code & 1)
	return (2+code)>>1 ^ mask - mask
}

// growLimits has the largest level for each number of bits. After a larger level, the codes use one bit more.
var growLimits = [7]int32{0, 3, 6, 12, 24, 48, math.MaxInt32}

// runSymbols reads the elements of macroblocks with variable-length codes. It implements [symbols].
type runSymbols struct {
	*slice
	// partitions has the readers for the elements, and for the coefficients of macroblocks without and with motion. A
	// reader is nil if its data is absent. A slice without partitions uses the same reader for all data.
	partitions [3]*bitio.Reader
	levels     *bitio.Reader // The reader for the coefficients of the current macroblock.
	run        int           // The number of macroblocks without data that remain, or -1.
}

// choose selects the reader for the coefficients of a macroblock.
//
// Parameters:
//   - t: the type of the macroblock.
func (r *runSymbols) choose(t blockType) error {
	r.levels = r.partitions[1+boolInt(!t.has(typeIntra))]
	if r.levels == nil {
		return invalid("list of partitions")
	}
	return nil
}

// skipped implements [symbols].
func (r *runSymbols) skipped() (bool, error) {
	if r.run < 0 {
		run := r.partitions[0].UE()
		if run > uint32(r.width*r.height) {
			return false, invalid("number of macroblocks without data")
		}
		r.run = int(run)
	}
	r.run--
	if r.run < 0 {
		return false, nil
	}
	if r.adaptive && r.y&1 == 0 && r.run == 0 {
		r.field = r.fieldFlag()
	}
	return true, nil
}

// fieldFlag implements [symbols].
func (r *runSymbols) fieldFlag() bool { return r.partitions[0].Flag() }

// kind implements [symbols].
func (r *runSymbols) kind() (interKind, int, error) {
	number := int(min(r.partitions[0].UE(), 1<<16))
	switch r.slice.kind {
	case bidirectionalSlice:
		if number < len(bidirectionalKinds) {
			return bidirectionalKinds[number], -1, nil
		}
		number -= len(bidirectionalKinds)
	case forwardSlice:
		if number < len(forwardKinds) {
			return forwardKinds[number], -1, nil
		}
		number -= len(forwardKinds)
	default:
		if r.switching && number > 0 {
			number--
		}
	}
	if number >= len(intraKinds) {
		return interKind{}, 0, invalid("type of a macroblock")
	}
	return interKind{}, number, nil
}

// rawSamples implements [symbols].
func (r *runSymbols) rawSamples(size int) ([]byte, error) {
	if err := r.choose(typeRaw); err != nil {
		return nil, err
	}
	r.levels.Align()
	rest := r.levels.Rest()
	if len(rest) < size {
		return nil, invalid("size of the data")
	}
	r.levels.Skip(8 * size)
	return rest[:size], nil
}

// largeTransform implements [symbols].
func (r *runSymbols) largeTransform() bool { return r.partitions[0].Flag() }

// mode implements [symbols].
func (r *runSymbols) mode(predicted int8) int8 {
	if r.partitions[0].Flag() {
		return predicted
	}
	mode := int8(r.partitions[0].Bits(3))
	if mode >= predicted {
		mode++
	}
	return mode
}

// chromaMode implements [symbols].
func (r *runSymbols) chromaMode() int { return int(r.partitions[0].UE()) }

// quarterKind implements [symbols].
func (r *runSymbols) quarterKind() (interKind, error) {
	kinds := forwardQuarters[:]
	if r.slice.kind == bidirectionalSlice {
		kinds = bidirectionalQuarters[:]
	}
	number := r.partitions[0].UE()
	if number >= uint32(len(kinds)) {
		return interKind{}, invalid("type of a quarter")
	}
	return kinds[number], nil
}

// reference implements [symbols].
func (r *runSymbols) reference(_, _, count int) int {
	if count == 2 {
		return int(r.partitions[0].Bit() ^ 1)
	}
	return int(r.partitions[0].UE())
}

// difference implements [symbols].
func (r *runSymbols) difference(_, _ int) (x, y int32, size difference, err error) {
	x = r.partitions[0].SE()
	return x, r.partitions[0].SE(), size, nil
}

// codedBlocks implements [symbols].
func (r *runSymbols) codedBlocks(t blockType) (int, error) {
	tables := [2][]uint8{interCoded[:], intraCoded[:]}
	if !r.hasSmallChroma() {
		tables = [2][]uint8{interCodedLuma[:], intraCodedLuma[:]}
	}
	table := tables[boolInt(t.has(typeIntra))]
	number := r.partitions[0].UE()
	if number >= uint32(len(table)) {
		return 0, invalid("number for the blocks with coefficients")
	}
	return int(table[number]), nil
}

// changeQP implements [symbols].
func (r *runSymbols) changeQP(t blockType) error {
	if err := r.choose(t); err != nil {
		return err
	}
	if !r.setQP(int(r.partitions[0].SE())) {
		return invalid("change of the quantizer")
	}
	return nil
}

// near returns the mean number of coefficients in the neighbors of a block.
//
// Parameters:
//   - at: the position of the block in the cache.
func (r *runSymbols) near(at int) int {
	n := int(r.cache.counts[at-1]) + int(r.cache.counts[at-cacheWidth])
	if n < countNotKnown {
		n = (n + 1) >> 1
	}
	return n & 31
}

// coefficients implements [symbols].
func (r *runSymbols) coefficients(kind coefficientKind, plane, index int, block []int32, scan []uint8, scales []int32) error {
	at := int(cacheIndex[index])
	switch kind {
	case lumaFirsts:
		return r.readLevels(at, int(cacheIndex[16*plane]), block, scan, nil)
	case lumaLarge:
		// The stream has four blocks with 16 coefficients.
		counts := &r.cache.counts
		for i := range 4 {
			at := int(cacheIndex[index+i])
			order := &allScans[boolInt(r.qp == 0 && r.sps.TransformBypass)][boolInt(r.field)].parts
			if err := r.readLevels(at, at, block, order[16*i:16*i+16], scales); err != nil {
				return err
			}
		}
		counts[at] += counts[at+1] + counts[at+cacheWidth] + counts[at+cacheWidth+1]
		return nil
	}
	return r.readLevels(at, at, block, scan, scales)
}

// readLevels reads one block of coefficients.
//
// Parameters:
//   - at: the position of the block in the cache of the numbers of coefficients.
//   - near: the position of the block whose neighbors select the table.
//   - block: the function writes the coefficients here.
//   - scan: the order of the coefficients.
//   - scales: the function multiplies the coefficients by these values, if there are any.
func (r *runSymbols) readLevels(at, near int, block []int32, scan []uint8, scales []int32) error {
	reader := r.levels
	var token int32
	switch len(scan) {
	case 4:
		token = reader.VLC(chromaTokenCodes)
	case 8:
		token = reader.VLC(tallTokenCodes)
	default:
		token = reader.VLC(tokenCodes[tokenTable[r.near(near)]])
	}
	if token < 0 {
		return invalid("number of coefficients")
	}
	count, ones := int(token>>2), int(token&3)
	r.cache.counts[at] = uint8(count)
	if count == 0 {
		return nil
	}
	if count > len(scan) {
		return invalid("number of coefficients")
	}

	var levels [16]int32
	signs := reader.Peek(3)
	reader.Skip(ones)
	for i := range 3 {
		levels[i] = 1 - int32(signs>>(2-i)&1)*2
	}
	if ones < count && !readLargeLevels(reader, &levels, ones, count) {
		return invalid("level of a coefficient")
	}

	zeros := 0
	if count < len(scan) {
		tables := zerosCodes
		switch len(scan) {
		case 4:
			tables = chromaZerosCodes
		case 8:
			tables = tallZerosCodes
		}
		zeros = int(reader.VLC(tables[count-1]))
	}
	position := zeros + count - 1
	for i := range count {
		to := uint8(0) // A damaged block can have a position before or after the block.
		if uint(position) < uint(len(scan)) {
			to = scan[position]
		}
		level := levels[i&15]
		if scales != nil {
			level = (level*scales[to] + 32) >> 6
		}
		block[to] = level << r.emptyBits >> r.emptyBits
		position--
		if zeros > 0 && i < count-1 {
			run := int(reader.VLC(runCodes[min(zeros, 7)-1]))
			zeros -= run
			position -= run
		}
	}
	if zeros < 0 {
		return invalid("number of zeros")
	}
	return nil
}

// readLargeLevels reads the levels that can have a size of more than one. It returns false if a level is not correct.
//
// Parameters:
//   - reader: the stream.
//   - levels: the function writes the levels here.
//   - ones: the number of levels before the first one.
//   - count: the number of levels.
func readLargeLevels(reader *bitio.Reader, levels *[16]int32, ones, count int) bool {
	size := boolInt(count > 10 && ones < 3)
	for i := ones; i < count; i++ {
		entry := levelTable[size][reader.Peek(levelBits)]
		reader.Skip(int(entry.length))
		level := int32(entry.value)
		if level >= levelEscape {
			zeros := int(level) - levelEscape
			if zeros == levelBits {
				zeros += reader.Zeros(32)
			}
			if zeros > 28 {
				return false
			}
			code := int32(zeros) << size
			switch {
			case zeros >= 15:
				code = 15 << max(size, 1)
				if zeros >= 16 {
					code += 1<<(zeros-3) - 4096
				}
				code += int32(reader.Bits(zeros - 3))
			case zeros == 14 && size == 0:
				code += int32(reader.Bits(4))
			default:
				code += int32(reader.Bits(size))
			}
			level = signedLevel(code)
		}
		if i == ones {
			// The first level cannot be one if there are fewer than three levels of one before it.
			if ones < 3 {
				level += level>>31 | 1
			}
			size = 1 + boolInt(uint32(level+3) > 6)
		} else if size < 6 && uint32(growLimits[size]+level) > 2*uint32(growLimits[size]) {
			size++
		}
		levels[i&15] = level
	}
	return true
}
