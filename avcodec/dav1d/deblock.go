// dav1d, filter for the edges of the blocks
// Copyright © 2018, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// The file COPYING has the licence.

// Ported to Go from src/lf_apply_tmpl.c, src/loopfilter_tmpl.c and src/lf_mask.c in dav1d 1.6.0.

package dav1d

// edgeLimit has the limits for a level of the filter. A larger difference between samples is probably an edge in the picture.
type edgeLimit struct{ edge, inner uint8 }

// edgeLimits has the limits for each level.
type edgeLimits [64]edgeLimit

// set calculates the limits.
//
// Parameters:
//   - sharpness: the sharpness in the frame header.
func (l *edgeLimits) set(sharpness int) {
	for level := range l {
		inner := level
		if sharpness > 0 {
			inner = min(level>>uint((sharpness+3)>>2), 9-sharpness)
		}
		inner = max(inner, 1)
		l[level] = edgeLimit{uint8(2*(level+2) + inner), uint8(inner)}
	}
}

// weaken changes the class of a part of an edge to a smaller class. If the class is already smaller, it does not change.
//
// Parameters:
//   - masks: the masks of the edge.
//   - position: the position of the part.
//   - half: refer to mark.
//   - class: the class.
func weaken(masks *[3][2]uint16, position, half int, class uint8) {
	word := position / half
	bit := uint16(1) << uint(position%half)
	old := uint8(0)
	for i := range masks {
		if masks[i][word]&bit != 0 {
			old = uint8(i)
		}
		masks[i][word] &^= bit
	}
	masks[min(old, class)][word] |= bit
}

// joinTiles corrects the masks at the edges between the tiles. The first stage does not know the transforms in the adjacent tiles.
//
// Parameters:
//   - y, end: the first row and the row after the end, in units of 4 samples.
func (p *parsing) joinTiles(y, end int) {
	tiles, log2 := &p.header.tiles, uint(p.squareLog2)
	hasChroma := p.header.deblocking.chroma != [2]int{}
	smallX, smallY := uint(p.smallX), uint(p.smallY)
	for column := 1; column < tiles.columns; column++ {
		x := tiles.columnStarts[column] << log2
		if x >= p.columns {
			break
		}
		area, start := p.area(x, y), (column-1)*32*p.areaRows
		for i := y; i < end; i++ {
			weaken(&area.luma[0][x&31], i&31, 16, p.rightEdges[0][start+i])
		}
		if hasChroma {
			for i := y >> smallY; i < (end+p.smallY)>>smallY; i++ {
				weaken(&area.chroma[0][x&31>>smallX], i&(31>>smallY), 16>>smallY, p.rightEdges[1][start+i])
			}
		}
	}
	for row := 1; row < tiles.rows; row++ {
		if tiles.rowStarts[row]<<log2 != y {
			continue
		}
		for column := range p.areaColumns {
			area, above := p.area(column*32, y), &p.above[(row-1)*p.areaColumns+column]
			width := min(32, p.visibleColumns-column*32)
			for i := range max(width, 0) {
				weaken(&area.luma[1][y&31], i, 16, above.lumaEdges[i])
			}
			if hasChroma {
				for i := range max(width+p.smallX, 0) >> smallX {
					weaken(&area.chroma[1][y&31>>smallY], i, 16>>smallX, above.chromaEdges[i])
				}
			}
		}
	}
}

// edgeRun is a line of edges in a plane. The edges have a length of 4 samples.
type edgeRun[P sample] struct {
	pix           []P
	start         int       // The position of the first sample after the line.
	along, across int       // The distance between two samples along the line, and the distance to the next sample across the line.
	masks         [3]uint32 // The edges for each class. Bit 0 is for the first edge.
	levels        [][2]uint8
	index         int // The level for the first edge.
	alongLevels   int // The distance between two levels along the line.
	acrossLevels  int
	kind          int     // The index of the level in an element of levels.
	sizes         *[3]int // The number of samples that the filter uses, for each class.
	limits        *edgeLimits
	most          int32
}

// The numbers of samples that the filters use.
var (
	lumaSizes   = [3]int{4, 8, 16}
	chromaSizes = [3]int{4, 6, 6}
)

// levelAt returns the level of the filter for an edge. The value 0 is for an edge without a filter.
//
// Parameters:
//   - i: the number of the edge.
func (r *edgeRun[P]) levelAt(i int) uint8 {
	at := r.index + i*r.alongLevels
	if level := r.levels[at][r.kind]; level != 0 {
		return level
	}
	return r.levels[at-r.acrossLevels][r.kind]
}

// filterRun filters the edges of a line.
//
// Parameters:
//   - r: the edges.
func filterRun[P sample](r *edgeRun[P]) {
	for all, i := r.masks[0]|r.masks[1]|r.masks[2], 0; all>>uint(i) != 0; i++ {
		if all>>uint(i)&1 == 0 {
			continue
		}
		level := r.levelAt(i)
		if level == 0 {
			continue
		}
		class := r.masks[1]>>uint(i)&1 | r.masks[2]>>uint(i)&1<<1
		for k := range 4 {
			filterEdge(r.pix, r.start+(4*i+k)*r.along, r.across, r.sizes[min(class, 2)], int32(level>>4), r.limits[level&63], r.most)
		}
	}
}

// filterEdge changes the samples near an edge if the differences are small.
//
// Parameters:
//   - pix: the samples.
//   - at: the position of the first sample after the edge.
//   - step: the distance between two samples.
//   - size: the number of samples that the filter uses.
//   - high: the limit for the differences of the inner samples of a large variation.
//   - limit: the other limits.
//   - most: the largest value of a sample.
func filterEdge[P sample](pix []P, at, step, size int, high int32, l edgeLimit, most int32) {
	one := (most + 1) >> 8
	v := func(i int) int32 { return int32(pix[at+i*step]) }
	set := func(i int, n int32) { pix[at+i*step] = P(n) }
	edge, inner := int32(l.edge)*one, int32(l.inner)*one
	high *= one
	p1, p0, q0, q1 := v(-2), v(-1), v(0), v(1)
	if abs(p1-p0) > inner || abs(q1-q0) > inner || abs(p0-q0)*2+abs(p1-q1)>>1 > edge {
		return
	}
	if size > 4 {
		p2, q2 := v(-3), v(2)
		if abs(p2-p1) > inner || abs(q2-q1) > inner {
			return
		}
		isFlat := abs(p2-p0) <= one && abs(p1-p0) <= one && abs(q1-q0) <= one && abs(q2-q0) <= one
		if size == 6 {
			if isFlat {
				set(-2, (3*p2+2*p1+2*p0+q0+4)>>3)
				set(-1, (p2+2*p1+2*p0+2*q0+q1+4)>>3)
				set(0, (p1+2*p0+2*q0+2*q1+q2+4)>>3)
				set(1, (p0+2*q0+2*q1+3*q2+4)>>3)
				return
			}
		} else {
			p3, q3 := v(-4), v(3)
			if abs(p3-p2) > inner || abs(q3-q2) > inner {
				return
			}
			isFlat = isFlat && abs(p3-p0) <= one && abs(q3-q0) <= one
			if isFlat && size == 16 {
				p6, p5, p4, q4, q5, q6 := v(-7), v(-6), v(-5), v(4), v(5), v(6)
				if abs(p6-p0) <= one && abs(p5-p0) <= one && abs(p4-p0) <= one &&
					abs(q4-q0) <= one && abs(q5-q0) <= one && abs(q6-q0) <= one {
					set(-6, (p6*7+p5*2+p4*2+p3+p2+p1+p0+q0+8)>>4)
					set(-5, (p6*5+p5*2+p4*2+p3*2+p2+p1+p0+q0+q1+8)>>4)
					set(-4, (p6*4+p5+p4*2+p3*2+p2*2+p1+p0+q0+q1+q2+8)>>4)
					set(-3, (p6*3+p5+p4+p3*2+p2*2+p1*2+p0+q0+q1+q2+q3+8)>>4)
					set(-2, (p6*2+p5+p4+p3+p2*2+p1*2+p0*2+q0+q1+q2+q3+q4+8)>>4)
					set(-1, (p6+p5+p4+p3+p2+p1*2+p0*2+q0*2+q1+q2+q3+q4+q5+8)>>4)
					set(0, (p5+p4+p3+p2+p1+p0*2+q0*2+q1*2+q2+q3+q4+q5+q6+8)>>4)
					set(1, (p4+p3+p2+p1+p0+q0*2+q1*2+q2*2+q3+q4+q5+q6*2+8)>>4)
					set(2, (p3+p2+p1+p0+q0+q1*2+q2*2+q3*2+q4+q5+q6*3+8)>>4)
					set(3, (p2+p1+p0+q0+q1+q2*2+q3*2+q4*2+q5+q6*4+8)>>4)
					set(4, (p1+p0+q0+q1+q2+q3*2+q4*2+q5*2+q6*5+8)>>4)
					set(5, (p0+q0+q1+q2+q3+q4*2+q5*2+q6*7+8)>>4)
					return
				}
			}
			if isFlat {
				set(-3, (3*p3+2*p2+p1+p0+q0+4)>>3)
				set(-2, (2*p3+p2+2*p1+p0+q0+q1+4)>>3)
				set(-1, (p3+p2+p1+2*p0+q0+q1+q2+4)>>3)
				set(0, (p2+p1+p0+2*q0+q1+q2+q3+4)>>3)
				set(1, (p1+p0+q0+2*q1+q2+2*q3+4)>>3)
				set(2, (p0+q0+q1+2*q2+3*q3+4)>>3)
				return
			}
		}
	}

	last := 128*one - 1
	between := func(v int32) int32 { return clip(v, -128*one, last) }
	if abs(p1-p0) > high || abs(q1-q0) > high {
		f := between(3*(q0-p0) + between(p1-q1))
		pix[at-step] = limit[P](p0+min(f+3, last)>>3, most)
		pix[at] = limit[P](q0-min(f+4, last)>>3, most)
		return
	}
	f := between(3 * (q0 - p0))
	first := min(f+4, last) >> 3
	pix[at-step] = limit[P](p0+min(f+3, last)>>3, most)
	pix[at] = limit[P](q0-first, most)
	f = (first + 1) >> 1
	pix[at-2*step] = limit[P](p1+f, most)
	pix[at+step] = limit[P](q1-f, most)
}

// deblock filters the edges of the blocks in a row of superblocks. It also changes some samples of the row above.
//
// Parameters:
//   - y: the position of the row in units of 4 samples.
func (s *sampleFilter[P]) deblock(y int) {
	if !s.hasMasks {
		return
	}
	end := min(y+s.square, s.visibleRows)
	if y >= end {
		return
	}
	s.joinTiles(y, end)
	for plane := range s.picture.planes {
		if plane > 0 && s.header.deblocking.chroma == [2]int{} {
			break
		}
		s.deblockColumns(plane, y, end)
		s.deblockRows(plane, y, end)
	}
}

// edgeRunOf returns the common properties of the edges in a plane.
//
// Parameters:
//   - plane: the plane.
func (s *sampleFilter[P]) edgeRunOf(plane int) edgeRun[P] {
	r := edgeRun[P]{pix: s.planes[plane], levels: s.levels[0], sizes: &lumaSizes, limits: &s.limits, most: s.most}
	if plane > 0 {
		r.levels, r.sizes, r.kind = s.levels[1], &chromaSizes, plane-1
	}
	return r
}

// deblockColumns filters the vertical edges in a row of superblocks.
//
// Parameters:
//   - plane: the plane.
//   - y, end: the first row and the row after the end, in units of 4 luma samples.
func (s *sampleFilter[P]) deblockColumns(plane, y, end int) {
	smallX, smallY := s.small(plane)
	stride, levelStride := s.picture.strides[plane], s.stride>>smallX
	first, half := uint(y&31>>smallY), uint(16>>smallY)
	count := uint((end - y + int(smallY)) >> smallY)
	y >>= smallY
	r := s.edgeRunOf(plane)
	r.along, r.across, r.alongLevels, r.acrossLevels = stride, 1, levelStride, 1
	size := 32 >> smallX
	for x := range (s.visibleColumns + int(smallX)) >> smallX {
		if x == 0 {
			continue
		}
		area := s.area(x<<smallX, y<<smallY)
		masks := &area.luma[0][x%size]
		if plane > 0 {
			masks = &area.chroma[0][x%size]
		}
		for i := range masks {
			m := &masks[i]
			mask := uint64(m[0])
			// A different goroutine can change the second half if it belongs to the subsequent row of superblocks.
			if first+count > half {
				mask |= uint64(m[1]) << half
			}
			r.masks[i] = uint32(mask >> first & (1<<count - 1))
		}
		r.start, r.index = 4*(y*stride+x), y*levelStride+x
		s.kernels.filterRun(&r)
	}
}

// deblockRows filters the horizontal edges in a row of superblocks.
//
// Parameters:
//   - plane: the plane.
//   - y, end: the first row and the row after the end, in units of 4 luma samples.
func (s *sampleFilter[P]) deblockRows(plane, y, end int) {
	smallX, smallY := s.small(plane)
	stride, levelStride := s.picture.strides[plane], s.stride>>smallX
	r := s.edgeRunOf(plane)
	r.along, r.across, r.alongLevels, r.acrossLevels = 1, stride, 1, levelStride
	if plane == 0 {
		r.kind = 1
	}
	half, size := uint(16>>smallX), 32>>smallX
	width := (s.visibleColumns + int(smallX)) >> smallX
	for i := y >> smallY; i < (end+int(smallY))>>smallY; i++ {
		if i == 0 {
			continue
		}
		for x := 0; x < width; x += size {
			area := s.area(x<<smallX, i<<smallY)
			masks := &area.luma[1][i&31]
			if plane > 0 {
				masks = &area.chroma[1][i&(31>>smallY)]
			}
			for k, m := range masks {
				r.masks[k] = uint32((uint64(m[0]) | uint64(m[1])<<half) & (1<<uint(min(size, width-x)) - 1))
			}
			r.start, r.index = 4*(i*stride+x), i*levelStride+x
			s.kernels.filterRun(&r)
		}
	}
}
