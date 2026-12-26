// dav1d, tiles and partitions
// Copyright © 2018-2021, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// The file COPYING has the licence.

// Ported to Go from src/decode.c and src/internal.h in dav1d 1.6.0.

package dav1d

import "errors"

// geometry has the sizes of a frame and of its parts. The unit is 4 samples, if the name does not contain a different unit.
type geometry struct {
	sequence *sequenceHeader
	header   *frameHeader

	columns, rows               int // The size of the coded frame. The numbers are even.
	visibleColumns, visibleRows int // The number of units that contain samples of the picture.
	stride                      int // The distance between two rows in the tables with one element for each unit.
	squareLog2                  int // The logarithm of the size of a superblock.
	square                      int // The size of a superblock.
	squareRows                  int // The number of rows of superblocks.
	areaColumns, areaRows       int // The number of areas with 128x128 samples.
	layout                      int // 0 for a picture without chroma, or the index in [largestTransforms].
	smallX, smallY              int // The value is 1 if the planes for chroma have half of the samples in this direction.
}

// newGeometry finds the sizes.
//
// Parameters:
//   - s: the sequence header.
//   - h: the frame header.
func newGeometry(s *sequenceHeader, h *frameHeader) geometry {
	g := geometry{
		sequence: s, header: h, squareLog2: 4 + number(s.largeSquares),
		columns: (h.codedWidth + 7) >> 3 << 1, rows: (h.height + 7) >> 3 << 1,
		visibleColumns: (h.codedWidth + 3) >> 2, visibleRows: (h.height + 3) >> 2,
		smallX: number(s.smallX), smallY: number(s.smallY), layout: 3 - number(s.smallX) - number(s.smallY),
	}
	if s.monochrome {
		g.layout, g.smallX, g.smallY = 0, 1, 1
	}
	g.square = 1 << uint(g.squareLog2)
	g.squareRows = (g.rows + g.square - 1) >> uint(g.squareLog2)
	g.areaColumns, g.areaRows = (g.columns+31)>>5, (g.rows+31)>>5
	g.stride = 32 * g.areaColumns
	return g
}

// quantizerTable has the quantizers for each segment and for each plane. The first quantizer is for the mean coefficient.
type quantizerTable [maxSegments][3][2]uint16

// set calculates the quantizers.
//
// Parameters:
//   - s: the sequence header.
//   - h: the frame header.
//   - index: the index of the quantizer in the frame or in the superblock.
func (q *quantizerTable) set(s *sequenceHeader, h *frameHeader, index int) {
	depth := (s.depth - 8) / 2
	for i := range q {
		base := index
		if h.segments.enabled {
			base = clip(index+h.segments.data.segments[i].quantizer, 0, 255)
		}
		for plane := range q[i] {
			q[i][plane] = [2]uint16{
				quantizerSteps[depth][clip(base+h.quantizer.meanDelta[plane], 0, 255)][0],
				quantizerSteps[depth][clip(base+h.quantizer.delta[plane], 0, 255)][1],
			}
		}
	}
}

// parsing has the data of a frame for the first stage of the decoder.
type parsing struct {
	geometry
	motion      motionFrame
	matrices    [transformSizes][3][]uint8 // The weights of the quantizers. A list is empty if all weights are equal.
	quantizers  quantizerTable
	scaled      [references]bool // The reference has a different size.
	orders      [references]int  // The positions of the references in the display order.
	above       []lineState      // One element for each area of 128x128 samples in each row of tiles.
	oldSegments []uint8          // The segments of the reference. The list is empty if it is not available.
	segments    []uint8          // The segments of this frame.
	filterPlan
}

// tileReader reads the elements of one tile.
type tileReader struct {
	*parsing
	symbols       symbolReader
	model         model
	vectors       motionTile // Contains the position of the tile.
	above         []lineState
	left          lineState
	row           *tileRow // Receives the elements.
	block         *block   // The current block.
	x, y          int      // The position of the current block.
	width, height int      // The size of the current block.
	visibleX      int      // The size of the part of the current block that is in the frame.
	visibleY      int

	quantizers       *quantizerTable
	quantizer        int
	ownQuantizers    quantizerTable
	levels           *levelTable
	levelChanges     [4]int8
	ownLevels        levelTable
	restorations     [3]restorationUnit // The last parameters for each plane.
	directionalIndex []int8             // The indexes of the directional filters in the current superblock.

	tokens       tokenList
	kinds        [32 * 32]uint8      // The types of the transforms for luma in an area of 128x128 samples.
	colors       [2][32][3][8]uint16 // The palettes above and at the left.
	cornerFilter uint8               // The filter of the last block with one reference.
	divisions    divisionMap
	matches      [2]uint64 // Refer to findMatches.
	search       candidates
}

// errTile shows that the data of a tile is not correct.
var errTile = errors.New("dav1d: incorrect data in a tile")

// newTileReader makes a reader.
//
// Parameters:
//   - p: the data of the frame.
func newTileReader(p *parsing) *tileReader { return &tileReader{parsing: p} }

// start prepares the reader for a tile.
//
// Parameters:
//   - data: the bytes of the tile.
//   - m: the probabilities at the start of the tile.
//   - column, row: the number of the tile in each direction.
func (t *tileReader) start(data []byte, m *model, column, row int) {
	tiles, log2 := &t.header.tiles, uint(t.squareLog2)
	t.model = *m
	t.symbols = newSymbolReader(data, !t.header.fixedModel)
	t.vectors.motionFrame = &t.motion
	t.vectors.columns = span{tiles.columnStarts[column] << log2, min(tiles.columnStarts[column+1]<<log2, t.columns)}
	t.vectors.rows = span{tiles.rowStarts[row] << log2, min(tiles.rowStarts[row+1]<<log2, t.rows)}
	t.above = t.parsing.above[row*t.areaColumns:][:t.areaColumns]
	t.quantizer, t.quantizers = t.header.quantizer.index, &t.parsing.quantizers
	t.levelChanges, t.levels = [4]int8{}, &t.frameLevels
	for plane := range t.restorations {
		t.restorations[plane] = initialRestoration
	}
}

// readRow reads a row of superblocks.
//
// Parameters:
//   - y: the position of the row in units of 4 samples.
//   - row: receives the elements.
func (t *tileReader) readRow(y int, row *tileRow) error {
	t.row, t.y = row, y
	usesVectors := !t.header.isIntra() || t.header.copiesFrame
	columns := t.vectors.columns
	columns8 := span{columns.start >> 1, columns.end >> 1}
	rows8 := span{y >> 1, (y + t.square) >> 1}
	if usesVectors {
		t.vectors.startRow(y>>uint(t.squareLog2), t.square)
	}
	if t.header.storedVectors {
		t.motion.project(columns8, rows8)
	}
	t.left.reset(t.header.isIntra())
	level := level64
	if t.sequence.largeSquares {
		level = level128
	}
	for x := columns.start; x < columns.end; x += t.square {
		t.x = x
		t.directionalIndex = t.area(x, y).directional[:]
		if level == level64 {
			t.directionalIndex = t.directionalIndex[x&16>>4+y&16>>3:][:1]
		}
		fill(t.directionalIndex, -1)
		t.readRestorations(x, y)
		if !t.readSquare(level, true, false) {
			return errTile
		}
	}
	if t.sequence.storedVectors && t.header.refresh != 0 && !t.header.isIntra() {
		t.vectors.store(columns8, rows8)
	}
	if t.hasMasks {
		t.keepRightEdge(y)
	}
	if t.symbols.count <= -15 {
		return errTile // The reader is after the end of the data.
	}
	return nil
}

// at returns the state of the units above the current superblock, and the position of the block in it.
func (t *tileReader) at() (above *lineState, x, y int) { return &t.above[t.x>>5], t.x & 31, t.y & 31 }

// splitProbability returns the probability that a block has four parts, if only a part of the block is in the frame.
//
// Parameters:
//   - list: the probabilities of the partitions.
//   - level: the level in the tree of blocks.
//   - isBelow: true if the lower half of the block is not in the frame.
func splitProbability(list *[partitions + 6]uint16, level int, isBelow bool) uint16 {
	if isBelow {
		p := list[partitionVertical-1] - list[partitionTopSplit] + list[partitionLeftSplit-1]
		if level != level128 {
			p += list[partitionVertical4-1] - list[partitionRightSplit]
		}
		return p
	}
	p := list[partitionHorizontal-1] - list[partitionHorizontal] + list[partitionSplit-1] - list[partitionLeftSplit]
	if level != level128 {
		p += list[partitionHorizontal4-1] - list[partitionHorizontal4]
	}
	return p
}

// readSquare reads the blocks of a square area. The result is false if the data is not correct.
//
// Parameters:
//   - level: the level in the tree of blocks.
//   - hasTopRight: true if the samples above the area and to the right of it are available.
//   - hasBottomLeft: true if the samples below the area and to the left of it are available.
func (t *tileReader) readSquare(level int, hasTopRight, hasBottomLeft bool) bool {
	half := 16 >> uint(level)
	isWide, isHigh := t.columns > t.x+half, t.rows > t.y+half
	if !isWide && !isHigh {
		return t.readPart(level, 0, hasTopRight, hasBottomLeft)
	}
	above, x, y := t.at()
	x, y = x>>1, y>>1
	context := above.partitions[x]>>uint(4-level)&1 + t.left.partitions[y]>>uint(4-level)&1<<1
	list := &t.model.modes.partitions[level][context]
	var partition int
	switch {
	case isWide && isHigh:
		partition = t.symbols.symbol(list[:], int(partitionCounts[level]))
	case t.symbols.bit(splitProbability(list, level, isWide)):
		partition = partitionSplit
	case isWide:
		partition = partitionHorizontal
	default:
		partition = partitionVertical
	}
	if t.layout == 2 {
		switch partition {
		case partitionVertical, partitionVertical4, partitionLeftSplit, partitionRightSplit:
			return false // The size of a block for chroma is not possible.
		}
	}

	if partition == partitionSplit && level < level8 {
		return t.readPart(level, 0, hasTopRight, hasBottomLeft) &&
			(!isWide || t.readPart(level, 1, hasTopRight, hasBottomLeft)) &&
			(!isHigh || t.readPart(level, 2, hasTopRight, hasBottomLeft)) &&
			(!isWide || !isHigh || t.readPart(level, 3, hasTopRight, hasBottomLeft))
	}
	edges := &edgeTable[level][number(hasTopRight)][number(hasBottomLeft)]
	if !t.readPartition(level, partition, half, edges) {
		return false
	}
	fill(above.partitions[x:x+half], partitionContexts[0][level][partition])
	fill(t.left.partitions[y:y+half], partitionContexts[1][level][partition])
	return true
}

// readPart reads one of the four squares in a square area.
//
// Parameters:
//   - level: the level of the area.
//   - n: the number of the square.
//   - hasTopRight, hasBottomLeft: the available samples for the area. Refer to readSquare.
func (t *tileReader) readPart(level, n int, hasTopRight, hasBottomLeft bool) bool {
	half := 16 >> uint(level)
	x, y := n&1*half, n>>1*half
	t.x, t.y = t.x+x, t.y+y
	ok := t.readSquare(level+1, n == 0 || n == 2 || n == 1 && hasTopRight, n == 0 || n == 2 && hasBottomLeft)
	t.x, t.y = t.x-x, t.y-y
	return ok
}

// readPartition reads the blocks of a partition. The parts that are not in the frame have no blocks.
//
// Parameters:
//   - level: the level in the tree of blocks.
//   - partition: the partition.
//   - half: half of the size of the area.
//   - edges: the available samples.
func (t *tileReader) readPartition(level, partition, half int, edges *partitionEdges) bool {
	sizes := &partitionSizes[level][partition]
	// read reads a block at a position in the area.
	read := func(x, y int, size uint8, edges edgeFlags) bool {
		t.x, t.y = t.x+x, t.y+y
		ok := t.x >= t.columns || t.y >= t.rows || t.readBlock(size, edges)
		t.x, t.y = t.x-x, t.y-y
		return ok
	}
	switch partition {
	case partitionNone:
		return read(0, 0, sizes[0], edges.whole)
	case partitionHorizontal:
		return read(0, 0, sizes[0], edges.horizontal[0]) && read(0, half, sizes[0], edges.horizontal[1])
	case partitionVertical:
		return read(0, 0, sizes[0], edges.vertical[0]) && read(half, 0, sizes[0], edges.vertical[1])
	case partitionSplit:
		if !read(0, 0, sizes[0], topRightAll|bottomLeftAll) {
			return false
		}
		filter := t.cornerFilter
		if !read(1, 0, sizes[0], edges.small[0]) || !read(0, 1, sizes[0], edges.small[1]) {
			return false
		}
		t.cornerFilter = filter
		return read(1, 1, sizes[0], edges.small[2])
	case partitionTopSplit:
		return read(0, 0, sizes[0], topRightAll|bottomLeftAll) && read(half, 0, sizes[0], edges.vertical[1]) &&
			read(0, half, sizes[1], edges.horizontal[1])
	case partitionBottomSplit:
		return read(0, 0, sizes[0], edges.horizontal[0]) && read(0, half, sizes[1], edges.vertical[0]) &&
			read(half, half, sizes[1], 0)
	case partitionLeftSplit:
		return read(0, 0, sizes[0], topRightAll|bottomLeftAll) && read(0, half, sizes[0], edges.horizontal[1]) &&
			read(half, 0, sizes[1], edges.vertical[1])
	case partitionRightSplit:
		return read(0, 0, sizes[0], edges.vertical[0]) && read(half, 0, sizes[1], edges.horizontal[0]) &&
			read(half, half, sizes[1], 0)
	case partitionHorizontal4:
		quarter := half / 2
		return read(0, 0, sizes[0], edges.horizontal[0]) && read(0, quarter, sizes[0], edges.horizontal4) &&
			read(0, half, sizes[0], bottomLeftAll) && read(0, half+quarter, sizes[0], edges.horizontal[1])
	}
	quarter := half / 2
	return read(0, 0, sizes[0], edges.vertical[0]) && read(quarter, 0, sizes[0], edges.vertical4) &&
		read(half, 0, sizes[0], topRightAll) && read(half+quarter, 0, sizes[0], edges.vertical[1])
}
