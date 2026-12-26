// dav1d, blocks
// Copyright © 2018, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// Copyright © 2018-2021, VideoLAN and dav1d authors
// The file COPYING has the licence.

// Ported to Go from src/levels.h and src/internal.h in dav1d 1.6.0.

package dav1d

import "sync"

// block contains the elements of one block that the second stage uses to make the samples.
type block struct {
	x, y            int16 // The position in units of 4 samples.
	size            uint8
	edges           edgeFlags
	segment         uint8
	intra           bool
	skip            bool // The block has no coefficients.
	hasChroma       bool
	transform       uint8 // The size of the transforms for luma, or the largest size if the block has motion.
	chromaTransform uint8
	splits          [2]uint16 // The divisions of the transforms.

	// These fields are for a block without motion.
	mode, chromaMode   uint8
	angle, chromaAngle int8
	chromaFactors      [2]int8 // The factors for a prediction from luma samples.
	smooth             [2]bool // An adjacent block has a smooth mode. The elements are for luma and for chroma.
	paletteSizes       [2]uint8

	// These fields are for a block with motion.
	filter         uint8
	interMode      uint8
	motion         uint8
	mix            uint8
	maskSign       bool
	wedge          uint8
	interIntra     uint8
	interIntraMode uint8
	above, left    uint8 // The number of the adjacent blocks for the overlapped motion.
	borrows        uint8 // The number of the adjacent blocks that share a block of chroma samples with this block.
	references     [2]int8
	vectors        [2]vector
}

// adjacentMotion has the motion of a block that is adjacent to the current block.
type adjacentMotion struct {
	reference      int8
	filter         uint8
	offset, length uint8 // The part of the edge of the current block, in units of 4 samples.
	vector         vector
}

// residue describes the coefficients of one transform.
type residue struct {
	last int16 // The index of the last coefficient that is not zero, or -1.
	kind uint8 // The type of the transform.
}

// chunkSize is the number of coefficients in a part of a [coefficientList].
const chunkSize = 1 << 15

// coefficientList gives the memory for the coefficients. The first stage takes the memory for each transform and writes the
// coefficients. The second stage then takes the same memory in the same order. It sets the coefficients to zero after use.
type coefficientList struct {
	chunks          []*[chunkSize]int32
	chunk, position int
}

// next returns the memory for a transform.
//
// Parameters:
//   - n: the number of coefficients.
func (c *coefficientList) next(n int) []int32 {
	if c.position+n > chunkSize {
		c.chunk, c.position = c.chunk+1, 0
	}
	if c.chunk == len(c.chunks) {
		c.chunks = append(c.chunks, chunks.Get().(*[chunkSize]int32))
	}
	start := c.position
	c.position += n
	return c.chunks[c.chunk][start:c.position]
}

// rewind goes back to the first transform.
func (c *coefficientList) rewind() { c.chunk, c.position = 0, 0 }

// release makes the memory available for other lists. The coefficients must be zero.
func (c *coefficientList) release() {
	for i, chunk := range c.chunks {
		chunks.Put(chunk)
		c.chunks[i] = nil
	}
	c.chunks = c.chunks[:0]
	c.rewind()
}

// chunks has memory for coefficients. All coefficients are zero.
var chunks = sync.Pool{New: func() any { return new([chunkSize]int32) }}

// tileRow has the elements of the blocks in one row of superblocks of a tile. The first stage of the decoder writes it, and the
// second stage reads it in the same order.
type tileRow struct {
	blocks       []block
	residues     []residue
	coefficients coefficientList
	palettes     [][8]uint16 // One palette for the luma samples of a block, and two for its chroma samples.
	indexes      []uint8     // The indexes in the palettes. There is one element for each sample.
	adjacent     []adjacentMotion
	warps        []warp // The motion of the blocks with the type motionWarped.
}

// clear removes all elements. The coefficients must be zero, or the list of the coefficients must be empty.
func (r *tileRow) clear() {
	r.blocks, r.residues, r.palettes = r.blocks[:0], r.residues[:0], r.palettes[:0]
	r.indexes, r.adjacent, r.warps = r.indexes[:0], r.adjacent[:0], r.warps[:0]
	r.coefficients.rewind()
}

// edgeFlags tells which samples outside a block are available for the prediction. There is one flag for each layout.
type edgeFlags uint8

const (
	topRight444 edgeFlags = 1 << iota
	topRight422
	topRight420
	bottomLeft444
	bottomLeft422
	bottomLeft420

	topRightAll   = topRight444 | topRight422 | topRight420
	bottomLeftAll = bottomLeft444 | bottomLeft422 | bottomLeft420
)

// partitionEdges has the flags for all partitions of a square block.
type partitionEdges struct {
	whole                  edgeFlags
	horizontal, vertical   [2]edgeFlags
	horizontal4, vertical4 edgeFlags    // For the second of four parts.
	small                  [3]edgeFlags // For the last three blocks of 4x4 samples.
}

// newPartitionEdges finds the flags for a square block.
//
// Parameters:
//   - level: the level in the tree of blocks.
//   - hasTopRight: true if the samples above the block and to the right of it are available.
//   - hasBottomLeft: true if the samples below the block and to the left of it are available.
func newPartitionEdges(level int, hasTopRight, hasBottomLeft bool) (e partitionEdges) {
	var all edgeFlags
	if hasTopRight {
		all |= topRightAll
	}
	if hasBottomLeft {
		all |= bottomLeftAll
	}
	e.whole = all
	e.horizontal[0], e.vertical[0] = all|bottomLeftAll, all|topRightAll
	if level == level8 {
		e.horizontal[1] = all & (bottomLeftAll | topRight420)
		e.vertical[1] = all & (topRightAll | bottomLeft420 | bottomLeft422)
		e.small = [3]edgeFlags{all&topRightAll | bottomLeft422, all | topRight444, all & (topRight420 | bottomLeft420 | bottomLeft422)}
		return e
	}
	e.horizontal[1], e.vertical[1] = all&bottomLeftAll, all&topRightAll
	e.horizontal4, e.vertical4 = bottomLeftAll, topRightAll
	if level == level16 {
		e.horizontal4 |= all & topRight420
		e.vertical4 |= all & (bottomLeft420 | bottomLeft422)
	}
	return e
}

// edgeTable has the flags for each level and for the availability of the samples. The second index is 1 if the samples at the top
// right are available, and the third index is 1 if the samples at the bottom left are available.
var edgeTable = func() (table [blockLevels][2][2]partitionEdges) {
	for level := range table {
		for i := range 4 {
			table[level][i>>1][i&1] = newPartitionEdges(level, i>>1 != 0, i&1 != 0)
		}
	}
	return table
}()
