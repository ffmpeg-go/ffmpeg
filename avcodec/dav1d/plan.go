// dav1d, data for the filters
// Copyright © 2018, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// Copyright © 2018-2021, VideoLAN and dav1d authors
// The file COPYING has the licence.

// Ported to Go from src/lf_mask.c, src/lf_mask.h and src/decode.c in dav1d 1.6.0.

package dav1d

// levelTable has the levels of the filter for the edges of the blocks. The indexes are the segment, the level, the reference plus one,
// and the type of the vector. There is one level for each direction in luma and one for each plane of chroma.
type levelTable [maxSegments][4][1 + references][2]uint8

// set calculates the levels.
//
// Parameters:
//   - h: the frame header.
//   - changes: the changes of the levels in the superblock.
func (t *levelTable) set(h *frameHeader, changes [4]int8) {
	if h.deblocking.luma == [2]int{} {
		*t = levelTable{}
		return
	}
	d := &h.deblocking
	for i := range t {
		for k := range t[i] {
			base, change := 0, int(changes[0])
			if k < 2 {
				base = d.luma[k]
			} else if base = d.chroma[k-2]; base == 0 {
				t[i][k] = [1 + references][2]uint8{}
				continue
			}
			if h.changes.separate {
				change = int(changes[k])
			}
			base = clip(clip(base+change, 0, 63)+h.segments.data.segments[i].levels[k], 0, 63)
			for r := range t[i][k] {
				for mode := range t[i][k][r] {
					level := base
					if d.hasDeltas {
						delta := d.deltas.references[r]
						if r > 0 {
							delta += d.deltas.modes[mode]
						}
						level = clip(base+delta<<uint(base>>5), 0, 63)
					}
					t[i][k][r][mode] = uint8(level)
				}
			}
		}
	}
}

// edgeMasks tells where the edges of the transforms are in an area of 128x128 samples. The first index is 0 for vertical edges and 1
// for horizontal edges. The second index is the position of the edge in units of 4 samples. The third index is the class of the
// smaller transform at the edge. Each bit of the two numbers is for a part of the edge with 4 samples.
type edgeMasks [2][32][3][2]uint16

// mark sets the bit for a part of an edge.
//
// Parameters:
//   - masks: the two numbers.
//   - position: the position of the part.
//   - half: the number of the positions in the first number.
func mark(masks *[2]uint16, position, half int) {
	if position >= half {
		masks[1] |= 1 << uint(position-half)
	} else {
		masks[0] |= 1 << uint(position)
	}
}

// markLines sets the bits for parallel edges.
//
// Parameters:
//   - masks: the masks for one direction.
//   - class: the class of the transforms.
//   - first, end, step: the positions of the edges.
//   - start, length: the part of the edges.
//   - half: refer to mark.
func markLines(masks *[32][3][2]uint16, class uint8, first, end, step, start, length, half int) {
	all := (uint64(1)<<uint(length) - 1) << uint(start)
	low, high := uint16(all&(1<<uint(half)-1)), uint16(all>>uint(half))
	for i := first; i < end; i += step {
		m := &masks[i][class]
		if low != 0 {
			m[0] |= low
		}
		if high != 0 {
			m[1] |= high
		}
	}
}

// markedBlock describes a block in one plane for the edge masks. The unit is 4 samples.
type markedBlock struct {
	x, y, width, height int
	halfX, halfY        int     // Refer to mark.
	largest             uint8   // The largest class of a transform.
	above, left         []uint8 // The classes of the adjacent transforms. The function replaces them.
}

// markBlock sets the bits for a block whose transforms have the same size.
//
// Parameters:
//   - masks: the masks of the area.
//   - b: the block.
//   - size: the size of the transforms.
//   - hasInner: true if the filter changes the edges in the block.
func (masks *edgeMasks) markBlock(b *markedBlock, size uint8, hasInner bool) {
	d := &transformDimensions[size]
	across, down := min(d.log2Width, b.largest), min(d.log2Height, b.largest)
	for i, class := range b.left[:b.height] {
		mark(&masks[0][b.x][min(class, across)], b.y+i, b.halfY)
	}
	for i, class := range b.above[:b.width] {
		mark(&masks[1][b.y][min(class, down)], b.x+i, b.halfX)
	}
	if hasInner {
		markLines(&masks[0], across, b.x+int(d.width), b.x+b.width, int(d.width), b.y, b.height, b.halfY)
		markLines(&masks[1], down, b.y+int(d.height), b.y+b.height, int(d.height), b.x, b.width, b.halfX)
	}
	fill(b.above[:b.width], down)
	fill(b.left[:b.height], across)
}

// divisionMap has the size of the transform that covers each unit of a block. The first index is 0 for the width and 1 for the height.
type divisionMap struct {
	classes [2][32][32]uint8
	steps   [2][32][32]uint8 // The size in units of 4 samples. It is only correct at the edges of a transform.
}

// divide writes the transforms of a part of a block.
//
// Parameters:
//   - size: the size of the part.
//   - depth: the number of divisions.
//   - x, y: the position in the block, in units of 4 samples.
//   - column, row: the position in the block, in units of the size of the part.
//   - splits: the divisions.
func (m *divisionMap) divide(size uint8, depth, x, y, column, row int, splits *[2]uint16) {
	d := &transformDimensions[size]
	width, height := int(d.width), int(d.height)
	if size != size4x4 && depth < 2 && splits[depth]>>uint(row*4+column)&1 != 0 {
		half := &transformDimensions[d.part]
		stepX, stepY := int(half.width), int(half.height)
		m.divide(d.part, depth+1, x, y, column*2, row*2, splits)
		if width >= height {
			m.divide(d.part, depth+1, x+stepX, y, column*2+1, row*2, splits)
		}
		if height >= width {
			m.divide(d.part, depth+1, x, y+stepY, column*2, row*2+1, splits)
			if width >= height {
				m.divide(d.part, depth+1, x+stepX, y+stepY, column*2+1, row*2+1, splits)
			}
		}
		return
	}
	across, down := min(d.log2Width, 2), min(d.log2Height, 2)
	for i := y; i < y+height; i++ {
		fill(m.classes[0][i][x:][:width], across)
		fill(m.classes[1][i][x:][:width], down)
		m.steps[0][i][x] = d.width
	}
	fill(m.steps[1][y][x:][:width], d.height)
}

// markDivided sets the bits for a luma block whose transforms can have different sizes.
//
// Parameters:
//   - masks: the masks of the area.
//   - b: the block.
//   - m: the transforms.
//   - hasInner: true if the filter changes the edges in the block.
func (masks *edgeMasks) markDivided(b *markedBlock, m *divisionMap, hasInner bool) {
	for i, class := range b.left[:b.height] {
		mark(&masks[0][b.x][min(class, m.classes[0][i][0])], b.y+i, 16)
	}
	for i, class := range b.above[:b.width] {
		mark(&masks[1][b.y][min(class, m.classes[1][0][i])], b.x+i, 16)
	}
	if hasInner {
		for y := range b.height {
			classes, steps := &m.classes[0][y], &m.steps[0][y]
			last := classes[0]
			for x := int(steps[0]); x < b.width; x += int(steps[x]) {
				mark(&masks[0][b.x+x][min(last, classes[x])], b.y+y, 16)
				last = classes[x]
			}
		}
		for x := range b.width {
			last := m.classes[1][0][x]
			for y := int(m.steps[1][0][x]); y < b.height; y += int(m.steps[1][y][x]) {
				class := m.classes[1][y][x]
				mark(&masks[1][b.y+y][min(last, class)], b.x+x, 16)
				last = class
			}
		}
	}
	for y := range b.height {
		b.left[y] = m.classes[0][y][b.width-1]
	}
	copy(b.above, m.classes[1][b.height-1][:b.width])
}

// filterArea has the data for the filters in an area of 128x128 samples.
type filterArea struct {
	luma, chroma edgeMasks
	directional  [4]int8       // The index of the strength for each part with 64x64 samples, or -1.
	coded        [16][2]uint16 // The units with coefficients. There is one row for 8 rows of samples, and one bit for 4 columns.
}

// markCoded sets the bits for a block with coefficients.
//
// Parameters:
//   - x, y: the position in the area, in units of 4 samples.
//   - width, height: the size of the block, in units of 4 samples.
func (a *filterArea) markCoded(x, y, width, height int) {
	bits := uint16((uint32(1)<<uint(min(width, 16)) - 1) << uint(x&15))
	for i := y >> 1; i < (y+height+1)>>1; i++ {
		a.coded[i][x>>4] |= bits
		if width == 32 {
			a.coded[i][1] |= bits
		}
	}
}

// restorationUnit has the parameters of the restoration filter for a part of a plane.
type restorationUnit struct {
	kind                 restorationType // It is not [restorationSwitchable].
	set                  uint8           // The index in [guidedStrengths].
	vertical, horizontal [3]int8
	weights              [2]int8
}

// initialRestoration has the prediction of the first parameters in a tile.
var initialRestoration = restorationUnit{vertical: [3]int8{3, -7, 15}, horizontal: [3]int8{3, -7, 15}, weights: [2]int8{-32, 31}}

// restorationPlane has the parameters of the restoration filter for one plane.
type restorationPlane struct {
	columns, rows int // The number of units.
	units         []restorationUnit
}

// filterPlan has the data of a frame for the filters. The first stage of the decoder writes it.
type filterPlan struct {
	hasMasks    bool // The frame uses the filter for the edges of the blocks.
	frameLevels levelTable
	limits      edgeLimits
	areas       []filterArea
	levels      [2][][2]uint8 // The levels for each unit of 4x4 samples: the two directions for luma, and the two planes for chroma.
	rightEdges  [2][]uint8    // The classes of the transforms at the right edge of each tile, for luma and for chroma.
	restored    [3]restorationPlane
}

// resetPlan prepares the data for the filters. The fields of the geometry must be correct.
func (p *parsing) resetPlan() {
	h, f := p.header, &p.filterPlan
	f.hasMasks = h.deblocking.luma != [2]int{}
	f.frameLevels.set(h, [4]int8{})
	f.limits.set(h.deblocking.sharpness)
	f.areas = sized(f.areas, p.areaColumns*p.areaRows)
	clear(f.areas)
	units := p.stride * 32 * p.areaRows
	f.levels[0] = sized(f.levels[0], units)
	f.levels[1] = sized(f.levels[1], units>>uint(p.smallX+p.smallY))
	for i := range f.rightEdges {
		f.rightEdges[i] = sized(f.rightEdges[i], 32*p.areaRows*h.tiles.columns)
	}
	for plane := range f.restored {
		r := &f.restored[plane]
		r.columns, r.rows = 0, 0
		if h.restoration.types[plane] == restorationNone {
			continue
		}
		log2 := uint(h.restoration.unitLog2[min(plane, 1)])
		half := 1 << log2 >> 1
		width, height := p.planeSize(plane)
		r.columns, r.rows = max(1, (width+half)>>log2), max(1, (height+half)>>log2)
		r.units = sized(r.units, r.columns*r.rows)
		clear(r.units)
	}
}

// planeSize returns the size of a plane of the output in samples.
//
// Parameters:
//   - plane: the plane.
func (g *geometry) planeSize(plane int) (width, height int) {
	if plane == 0 {
		return g.header.width, g.header.height
	}
	return (g.header.width + g.smallX) >> uint(g.smallX), (g.header.height + g.smallY) >> uint(g.smallY)
}

// area returns the data for the area of 128x128 samples that contains a position.
//
// Parameters:
//   - x, y: the position in units of 4 samples.
func (p *parsing) area(x, y int) *filterArea { return &p.areas[y>>5*p.areaColumns+x>>5] }

// setLevels sets the levels of a block in one plane, or in the two planes for chroma.
//
// Parameters:
//   - chroma: 1 for the planes with chroma.
//   - b: the block.
//   - v: the two levels.
func (t *tileReader) setLevels(chroma int, b *markedBlock, v [2]uint8) {
	x, y, stride := t.x, t.y, t.stride
	if chroma != 0 {
		x, y, stride = x>>uint(t.smallX), y>>uint(t.smallY), stride>>uint(t.smallX)
	}
	for i := range b.height {
		fill(t.filterPlan.levels[chroma][(y+i)*stride+x:][:b.width], v)
	}
}

// markedLuma returns the luma part of the current block. The width or the height can be zero.
func (t *tileReader) markedLuma() markedBlock {
	line, x, y := t.at()
	return markedBlock{
		x: x, y: y, width: min(t.width, t.visibleColumns-t.x), height: min(t.height, t.visibleRows-t.y),
		halfX: 16, halfY: 16, largest: 2, above: line.lumaEdges[x:], left: t.left.lumaEdges[y:],
	}
}

// markChroma sets the levels and the edges for the chroma part of the current block.
//
// Parameters:
//   - levels: the two levels.
//   - size: the size of the transforms.
//   - hasInner: true if the filter changes the edges in the block.
func (t *tileReader) markChroma(levels [2]uint8, size uint8, hasInner bool) {
	if !t.block.hasChroma || t.header.deblocking.chroma == [2]int{} {
		return
	}
	line, x, y := t.at()
	smallX, smallY := uint(t.smallX), uint(t.smallY)
	x, y = x>>smallX, y>>smallY
	b := markedBlock{
		x: x, y: y, halfX: 16 >> smallX, halfY: 16 >> smallY, largest: 1, above: line.chromaEdges[x:], left: t.left.chromaEdges[y:],
		width:  min((t.visibleColumns+t.smallX)>>smallX-t.x>>smallX, (t.width+t.smallX)>>smallX),
		height: min((t.visibleRows+t.smallY)>>smallY-t.y>>smallY, (t.height+t.smallY)>>smallY),
	}
	if b.width <= 0 || b.height <= 0 {
		return
	}
	t.setLevels(1, &b, levels)
	t.area(t.x, t.y).chroma.markBlock(&b, size, hasInner)
}

// markIntra sets the levels and the edges for a block without motion.
func (t *tileReader) markIntra() {
	b := t.block
	levels := &t.levels[b.segment]
	if m := t.markedLuma(); m.width > 0 && m.height > 0 {
		t.setLevels(0, &m, [2]uint8{levels[0][0][0], levels[1][0][0]})
		t.area(t.x, t.y).luma.markBlock(&m, b.transform, true)
	}
	t.markChroma([2]uint8{levels[2][0][0], levels[3][0][0]}, b.chromaTransform, true)
}

// markInter sets the levels and the edges for a block with motion.
func (t *tileReader) markInter() {
	b := t.block
	r, global := b.references[0]+1, uint8(vectorGlobal)
	if b.mix != mixNone {
		global = pairGlobalGlobal
	}
	mode := number(b.interMode != global)
	levels := &t.levels[b.segment]
	size, chromaSize := b.transform, b.chromaTransform
	if t.header.segments.lossless[b.segment] {
		size, chromaSize = size4x4, size4x4
	}
	if m := t.markedLuma(); m.width > 0 && m.height > 0 {
		t.setLevels(0, &m, [2]uint8{levels[0][r][mode], levels[1][r][mode]})
		d := &transformDimensions[size]
		for y := 0; y < m.height; y += int(d.height) {
			for x := 0; x < m.width; x += int(d.width) {
				t.divisions.divide(size, 0, x, y, x/int(d.width), y/int(d.height), &b.splits)
			}
		}
		t.area(t.x, t.y).luma.markDivided(&m, &t.divisions, !b.skip)
	}
	t.markChroma([2]uint8{levels[2][r][mode], levels[3][r][mode]}, chromaSize, !b.skip)
}

// keepRightEdge keeps the classes of the transforms at the right edge of the tile.
//
// Parameters:
//   - y: the position of the row of superblocks, in units of 4 samples.
func (t *tileReader) keepRightEdge(y int) {
	start := (t.vectors.columns.start >> uint(t.squareLog2))
	column := 0
	for t.header.tiles.columnStarts[column] < start {
		column++
	}
	rows := 32 * t.areaRows
	copy(t.rightEdges[0][column*rows+y:][:t.square], t.left.lumaEdges[y&31:])
	small := uint(t.smallY)
	copy(t.rightEdges[1][column*rows+y>>small:][:t.square>>small], t.left.chromaEdges[y&31>>small:])
}

// readRestorations reads the parameters of the restoration filter for the units that start in a superblock.
//
// Parameters:
//   - x, y: the position of the superblock, in units of 4 samples.
func (t *tileReader) readRestorations(x, y int) {
	for plane := range t.restored {
		p := &t.restored[plane]
		if p.columns == 0 {
			continue
		}
		smallX, smallY := uint(0), uint(0)
		if plane > 0 {
			smallX, smallY = uint(t.smallX), uint(t.smallY)
		}
		log2 := uint(t.header.restoration.unitLog2[min(plane, 1)])
		position := 4 * y >> smallY
		row := position >> log2
		if position&(1<<log2-1) != 0 || row >= p.rows {
			continue
		}
		// first returns the first unit that starts at a position or after it.
		first := func(x int) int {
			if t.header.codedWidth == t.header.width {
				return (4*x>>smallX + 1<<log2 - 1) >> log2
			}
			return (4*x*t.header.scale>>smallX + 8<<log2 - 1) >> (log2 + 3)
		}
		for column := first(x); column < min(first(x+t.square), p.columns); column++ {
			t.readRestoration(&p.units[row*p.columns+column], plane)
		}
	}
}

// readRestoration reads the parameters of the restoration filter for one unit.
//
// Parameters:
//   - u: receives the parameters.
//   - plane: the plane.
func (t *tileReader) readRestoration(u *restorationUnit, plane int) {
	r, m := &t.symbols, &t.model.modes
	last := &t.restorations[plane]
	kind := restorationNone
	switch t.header.restoration.types[plane] {
	case restorationSwitchable:
		kind = [3]restorationType{restorationNone, restorationWiener, restorationGuided}[r.symbol(m.restorations[:], 2)]
	case restorationWiener:
		if r.adaptiveBit(&m.usesWiener) {
			kind = restorationWiener
		}
	case restorationGuided:
		if r.adaptiveBit(&m.usesGuided) {
			kind = restorationGuided
		}
	}
	// near reads a value from its difference to the last value.
	near := func(last int8, offset, count, bits int) int8 {
		return int8(r.near(int(last)+offset, count, bits) - offset)
	}
	switch kind {
	case restorationNone:
		return
	case restorationWiener:
		for _, list := range [2]*[3]int8{&last.vertical, &last.horizontal} {
			if plane == 0 {
				list[0] = near(list[0], 5, 16, 1)
			} else {
				list[0] = 0
			}
			list[1], list[2] = near(list[1], 23, 32, 2), near(list[2], 17, 64, 3)
		}
	default:
		last.set = uint8(r.bits(4))
		strengths := &guidedStrengths[last.set]
		if strengths[0] != 0 {
			last.weights[0] = near(last.weights[0], 96, 128, 4)
		} else {
			last.weights[0] = 0
		}
		if strengths[1] != 0 {
			last.weights[1] = near(last.weights[1], 32, 128, 4)
		} else {
			last.weights[1] = 95
		}
	}
	last.kind = kind
	*u = *last
}
