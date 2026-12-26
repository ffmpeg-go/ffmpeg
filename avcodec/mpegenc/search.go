// Search for the motion of a block
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2002-2004 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/motion_est.c and libavcodec/motion_est_template.c in FFmpeg 9.1.

package mpegenc

import (
	"cmp"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/avsort"
)

const (
	maxVector   = 4096          // The limit of a motion vector.
	maxDistance = 2 * maxVector // The limit of the difference between two motion vectors.

	mapSize  = 64 // The number of positions in the map of a search.
	mapShift = 3
	mapBits  = 11 // The number of bits for each coordinate in the map.

	impossible = 256 * 256 * 256 * 32 // The score of a position that is not permitted.
)

// vector is a motion vector in a table.
type vector struct{ x, y int16 }

// point returns the vector with integers.
func (v vector) point() point { return point{int(v.x), int(v.y)} }

// point is a position or a motion vector. Its unit is a pixel, half a pixel or a quarter of a pixel.
type point struct{ x, y int }

// vector returns the point for a table.
func (p point) vector() vector { return vector{int16(p.x), int16(p.y)} }

// add returns the sum of two points.
func (p point) add(q point) point { return point{p.x + q.x, p.y + q.y} }

// sub returns the difference between two points.
func (p point) sub(q point) point { return point{p.x - q.x, p.y - q.y} }

// scale multiplies a point.
func (p point) scale(v int) point { return point{p.x * v, p.y * v} }

// shift removes the lowest bits of a point.
func (p point) shift(bits uint) point { return point{p.x >> bits, p.y >> bits} }

// scaleDown divides a point and rounds to zero.
func (p point) scaleDown(v int) point { return point{p.x / v, p.y / v} }

// halve divides a point by two and rounds to zero.
func (p point) halve() point { return p.scaleDown(2) }

// clip limits a point to an area.
func (p point) clip(low, high point) point {
	return point{max(low.x, min(p.x, high.x)), max(low.y, min(p.y, high.y))}
}

// inside tells if a point is in an area. The edges are a part of the area.
func (p point) inside(low, high point) bool {
	return p.x >= low.x && p.y >= low.y && p.x <= high.x && p.y <= high.y
}

// between tells if a point is in an area, but not at its edges.
func (p point) between(low, high point) bool {
	return p.x > low.x && p.y > low.y && p.x < high.x && p.y < high.y
}

// medianPoint returns the median of each coordinate.
func medianPoint(a, b, c point) point {
	return point{blocks.Median(a.x, b.x, c.x), blocks.Median(a.y, b.y, c.y)}
}

// comparer is a method to compare blocks with its options.
type comparer struct {
	method    comparison
	functions [blocks.Sizes]compareFunc
	chroma    bool // Also compare the chroma.
}

// newComparer finds the functions of a method.
//
// Parameters:
//   - method: the method with its flags.
func newComparer(method comparison) (c comparer, ok bool) {
	set, ok := comparisons[method.method()]
	return comparer{method: method, functions: set.difference, chroma: method&compareChroma != 0}, ok
}

// window is a position in each plane of a picture.
type window struct {
	planes [3][]byte
	at     [3]int // The index of the position.
}

// move returns a window that is at a different position of the luma. The chroma does not change.
//
// Parameters:
//   - offset: the number of bytes.
func (w window) move(offset int) window {
	w.at[0] += offset
	return w
}

// moveAll returns a window that is at a different position of all planes.
//
// Parameters:
//   - luma, chroma: the number of bytes.
func (w window) moveAll(luma, chroma int) window {
	w.at[0] += luma
	w.at[1] += chroma
	w.at[2] += chroma
	return w
}

// pixels returns the pixels from a position.
//
// Parameters:
//   - plane: the index of the plane.
//   - offset: the number of bytes from the position of the window.
func (w *window) pixels(plane, offset int) []byte { return w.planes[plane][w.at[plane]+offset:] }

// penalties has the cost of one bit in the scores of each step of the search.
type penalties struct{ pre, full, sub, final int }

// motionSearch is the state of the motion search in a slice.
type motionSearch struct {
	still    bool // The block did not move. The other steps of the search do nothing.
	prePass  bool
	diameter int // The size and the type of the search pattern.
	limits   struct{ low, high point }

	predicted point // The bits for a vector depend on the difference to this vector.
	costs     *[2*maxDistance + 1]uint8
	penalty   penalties

	direct         bool     // The vector is a correction for the vectors of the direct mode.
	coLocated      [4]point // The vectors at the same position in the next picture.
	directBasis    [4]point // The vectors of the direct mode without the correction.
	directBackward [4]point // The vectors to the next picture if the correction is zero.
	source, target [4]window
	stride         [3]int // The distance between two rows of each plane.
	scratch        []byte // A block during the search.
	generation     uint32 // Tells which values in the map are from this search.
	positions      [mapSize]uint32
	scores         [mapSize]uint32
	varianceSum    int // The sum of the variances of the macroblocks.
	differenceSum  int // The same sum for the differences after the motion.
	sceneChange    int
	pixelMode      blocks.Mode // How to round if there is only one block.
	onlySAD        bool        // All steps compare the sum of the absolute differences.
}

// cost returns the number of bits for a vector, multiplied by the cost of a bit.
//
// Parameters:
//   - v: the vector in the unit of the format.
//   - factor: the cost of a bit.
func (m *motionSearch) cost(v point, factor int) int {
	d := v.sub(m.predicted)
	return (int(m.costs[d.x+maxDistance]) + int(m.costs[d.y+maxDistance])) * factor
}

// probe searches for the best position of one block. The positions are full pixels until the last step.
type probe struct {
	*slice
	m              *motionSearch
	full           *comparer
	factor         int // The cost of a bit.
	size, height   int // Refer to [blocks.Sizes].
	source, target int // The indexes of the windows.
	shift          uint

	best  point
	score int
}

// newProbe starts a search for a block.
//
// Parameters:
//   - size, height: the size of the block. Refer to [blocks.Sizes].
//   - source, target: the indexes of the windows for the block and for the picture to search.
func (s *slice) newProbe(size, height, source, target int) probe {
	s.motion.generation += 1 << (2 * mapBits)
	if s.motion.generation == 0 {
		s.motion.generation = 1 << (2 * mapBits)
		s.motion.positions = [mapSize]uint32{}
	}
	return probe{
		slice: s, m: &s.motion, full: &s.compareFull, factor: s.motion.penalty.full,
		size: size, height: height, source: source, target: target, shift: s.vectorShift,
	}
}

// compare compares the block with a position.
//
// Parameters:
//   - c: the method.
//   - v: the position in full pixels.
//   - part: the part of a pixel to add to the position.
func (p *probe) compare(c *comparer, v, part point) int {
	if p.m.direct {
		return p.compareDirect(c, v, part)
	}
	m, stride := p.m, p.m.stride[0]
	source, target := &m.source[p.source], &m.target[p.target]
	block := source.pixels(0, 0)
	pixels := target.pixels(0, v.x+v.y*stride)
	score, chroma := 0, point{v.x & 1, v.y & 1}
	if part == (point{}) {
		score = c.functions[p.size](p.slice, block, pixels, stride, p.height)
	} else {
		p.moveBlock(m.pixelMode, m.scratch, pixels, stride, p.size, p.height, part)
		if p.quarter {
			half := part.add(v.scale(4)).halve()
			chroma = point{(half.x>>1 | half.x) & 1, (half.y>>1 | half.y) & 1}
		} else {
			chroma = point{chroma.x | part.x, chroma.y | part.y}
		}
		score = c.functions[p.size](p.slice, m.scratch, block, stride, p.height)
	}
	if c.chroma && p.size == blocks.Size16 {
		scratch, stride := m.scratch[16*stride:], m.stride[1]
		offset := v.x>>1 + (v.y>>1)*stride
		for i := range 2 {
			blocks.HalfPels[m.pixelMode][blocks.Size8][chroma.x+chroma.y*2].Best(scratch[8*i:], target.pixels(1+i, offset), stride, p.height>>1)
		}
		for i := range 2 {
			score += c.functions[blocks.Size8](p.slice, scratch[8*i:], source.pixels(1+i, 0), stride, p.height>>1)
		}
	}
	return score
}

// moveBlock copies a block that moves by a part of a pixel.
//
// Parameters:
//   - mode, dst, src, stride: refer to [quarterFilter.move].
//   - size, height: refer to [blocks.Sizes].
//   - part: the part of a pixel.
func (s *slice) moveBlock(mode blocks.Mode, dst, src []byte, stride, size, height int, part point) {
	if !s.quarter {
		blocks.HalfPels[mode][size][part.x+part.y*2].Best(dst, src, stride, height)
		return
	}
	width := 16 >> size
	s.quarterFilter.Move(mode, dst, src, stride, min(width, height), part.x+part.y*4)
	if height < width { // This is a field. It has two squares.
		s.quarterFilter.Move(mode, dst[8:], src[8:], stride, height, part.x+part.y*4)
	}
}

// compareDirect compares a macroblock with the average of two positions that depend on the next picture. The parameters are
// the same as for [probe.compare].
func (p *probe) compareDirect(c *comparer, v, part point) int {
	m := p.m
	limit := point{m.limits.high.x << p.shift, m.limits.high.y << p.shift}
	correction := part.add(v.scale(1 << p.shift))
	if v.x < m.limits.low.x || v.y < m.limits.low.y || correction.x > limit.x || correction.y > limit.y {
		return impossible
	}
	stride, mask := m.stride[0], 1<<p.shift-1
	count, size, height := 1, blocks.Size16, 16
	if p.vectorType == motion8x8 {
		count, size, height = 4, blocks.Size8, 8
	}
	for i := range count {
		forward, backward := m.directBasis[i].add(correction), m.directBackward[i]
		if correction.x != 0 {
			backward.x = forward.x - m.coLocated[i].x
		}
		if correction.y != 0 {
			backward.y = forward.y - m.coLocated[i].y
		}
		for j, move := range [2]point{forward, backward} {
			mode, target := m.pixelMode, &m.target[2*j]
			if j == 1 {
				mode = blocks.Average
			}
			full, rest := move.shift(p.shift), point{move.x & mask, move.y & mask}
			src := target.pixels(0, full.x+full.y*stride)
			dst := m.scratch[8*(i&1)+8*stride*(i>>1):]
			if p.quarter && count == 1 {
				// FFmpeg moves four small blocks in this mode. The filter then has a mirror in the middle.
				for k := range 4 {
					offset := 8*(k&1) + 8*stride*(k>>1)
					p.moveBlock(mode, dst[offset:], src[offset:], stride, blocks.Size8, 8, rest)
				}
				continue
			}
			p.moveBlock(mode, dst, src, stride, size, height, rest)
		}
	}
	return c.functions[blocks.Size16](p.slice, m.scratch, m.source[p.source].pixels(0, 0), stride, 16)
}

// measure compares a position if it is not in the map. The result is the score with the cost of the vector.
//
// Parameters:
//   - v: the position.
func (p *probe) measure(v point) (score int, isNew bool) {
	key := uint32(v.y)<<mapBits + uint32(v.x) + p.m.generation
	index := (v.y<<mapShift + v.x) & (mapSize - 1)
	if p.m.positions[index] == key {
		return 0, false
	}
	score = p.compare(p.full, v, point{})
	p.m.positions[index], p.m.scores[index] = key, uint32(score)
	return score + p.m.cost(v.scale(1<<p.shift), p.factor), true
}

// try measures a position and keeps it if it is the best one.
//
// Parameters:
//   - v: the position.
func (p *probe) try(v point) bool {
	score, isNew := p.measure(v)
	if !isNew || score >= p.score {
		return false
	}
	p.best, p.score = v, score
	return true
}

// tryLimited does the same as [probe.try] after it moves the position into the limits.
func (p *probe) tryLimited(v point) { p.try(v.clip(p.m.limits.low, p.m.limits.high)) }

// isKnown tells if the map has the score of a position.
//
// Parameters:
//   - v: the position.
func (p *probe) isKnown(v point) bool {
	return p.m.positions[(v.y<<mapShift+v.x)&(mapSize-1)] == uint32(v.y)<<mapBits+uint32(v.x)+p.m.generation
}

// scoreAt returns the score in the map. The score does not contain the cost of the vector.
//
// Parameters:
//   - v: the position.
func (p *probe) scoreAt(v point) int { return int(int32(p.m.scores[(v.y<<mapShift+v.x)&(mapSize-1)])) }

// refineSearch moves the best position step by step. The diameter selects the pattern.
func (p *probe) refineSearch() {
	p.full = &p.compareFull
	switch d := p.m.diameter; {
	case d == -1:
		p.searchFunny()
	case d < -1:
		p.searchAdaptive()
	case d < 2:
		p.searchSmall()
	case d > 1024:
		p.searchAll()
	case d > 768:
		p.searchUneven()
	case d > 512:
		p.searchHexagon(d & 0xFF)
	case d > 256:
		p.searchOctagon()
	default:
		p.searchGrowing()
	}
}

// neighbors are the four positions around a position. The direction i is the opposite of the direction i^2.
var neighbors = [4]point{{-1, 0}, {0, -1}, {1, 0}, {0, 1}}

// searchSmall tries the four neighbors until none of them is better.
func (p *probe) searchSmall() {
	// The last step needs the score of the best position and its neighbors.
	if !p.isKnown(p.best) {
		p.measure(p.best)
	}
	low, high := p.m.limits.low, p.m.limits.high
	for direction := -1; ; {
		start, next := p.best, -1
		// The start can be out of the limits. Then, the steps in the direction of the area are possible.
		free := [4]bool{start.x > low.x, start.y > low.y, start.x < high.x, start.y < high.y}
		for i, step := range neighbors {
			if free[i] && direction != i^2 && p.try(start.add(step)) {
				next = i
			}
		}
		if next < 0 {
			return
		}
		direction = next
	}
}

// tryDiamond tries four positions with the same distance from a center.
//
// Parameters:
//   - center: the center.
//   - size: the distance.
//   - offset: the distance from the corners of the diamond.
func (p *probe) tryDiamond(center point, size, offset int) {
	p.try(center.add(point{offset, size - offset}))
	p.try(center.add(point{size - offset, -offset}))
	p.try(center.add(point{-offset, offset - size}))
	p.try(center.add(point{offset - size, offset}))
}

// searchFunny tries diamonds with the sizes 1, 2 and 4.
func (p *probe) searchFunny() {
	for size := 1; size <= 4; {
		center, border := p.best, point{size, size}
		if center.sub(border).inside(p.m.limits.low, p.m.limits.high) && center.add(border).inside(p.m.limits.low, p.m.limits.high) {
			for offset := 0; offset < size; offset += 2 {
				p.tryDiamond(center, size, offset)
			}
		}
		if size *= 2; p.best != center {
			size = 1
		}
	}
}

// nextSize returns the next smaller size of a pattern.
//
// Parameters:
//   - size: the current size.
//   - slow: true to decrease the size by one, and false to divide it by two.
func nextSize(size int, slow bool) int {
	if slow {
		return size - 1
	}
	return size >> 1
}

// searchHexagon tries hexagons that become smaller.
//
// Parameters:
//   - size: the first size.
func (p *probe) searchHexagon(size int) {
	for slow := size&(size-1) != 0; size > 0; size = nextSize(size, slow) {
		for {
			center := p.best
			p.tryLimited(center.add(point{-size, 0}))
			p.tryLimited(center.add(point{size, 0}))
			p.tryLimited(center.add(point{size >> 1, size}))
			p.tryLimited(center.add(point{size >> 1, -size}))
			if size > 1 {
				p.tryLimited(center.add(point{-size >> 1, size}))
				p.tryLimited(center.add(point{-size >> 1, -size}))
			}
			if p.best == center {
				break
			}
		}
	}
}

// searchOctagon tries octagons that become smaller.
func (p *probe) searchOctagon() {
	size := p.m.diameter & 0xFF
	for slow := size&(size-1) != 0; size > 0; size = nextSize(size, slow) {
		for {
			center := p.best
			for _, corner := range [8]point{{-2, 0}, {-1, -1}, {0, -2}, {1, -1}, {2, 0}, {1, 1}, {0, 2}, {-1, 1}} {
				p.tryLimited(center.add(corner.scale(size)))
			}
			if p.best == center {
				break
			}
		}
	}
	center := p.best
	for _, step := range [4]point{{1, 0}, {0, 1}, {-1, 0}, {0, -1}} {
		p.tryLimited(center.add(step))
	}
}

// searchUneven tries a cross, a square and then large hexagons.
func (p *probe) searchUneven() {
	size := p.m.diameter & 0xFE
	low, high := p.m.limits.low, p.m.limits.high
	center := p.best
	for x := max(center.x-size+1, low.x); x <= min(center.x+size-1, high.x); x += 2 {
		p.try(point{x, center.y})
	}
	for y := max(center.y-size/2+1, low.y); y <= min(center.y+size/2-1, high.y); y += 2 {
		p.try(point{center.x, y})
	}
	center = p.best
	p.trySquare(center.sub(point{2, 2}), center.add(point{2, 2}))
	for i := 1; i <= size/4; i++ {
		for _, corner := range [16]point{
			{-4, -2}, {-4, -1}, {-4, 0}, {-4, 1}, {-4, 2}, {4, -2}, {4, -1}, {4, 0}, {4, 1}, {4, 2},
			{-2, 3}, {0, 4}, {2, 3}, {-2, -3}, {0, -4}, {2, -3},
		} {
			p.tryLimited(center.add(corner.scale(i)))
		}
	}
	p.searchHexagon(2)
}

// trySquare tries all positions in an area.
//
// Parameters:
//   - low, high: the corners of the area.
func (p *probe) trySquare(low, high point) {
	for y := max(low.y, p.m.limits.low.y); y <= min(high.y, p.m.limits.high.y); y++ {
		for x := max(low.x, p.m.limits.low.x); x <= min(high.x, p.m.limits.high.x); x++ {
			p.try(point{x, y})
		}
	}
}

// searchAll tries all positions around zero.
func (p *probe) searchAll() {
	size := p.m.diameter & 0xFF
	p.trySquare(point{-size, -size}, point{size, size})
	// The last step needs the scores of the neighbors. In FFmpeg, the result has the last score, but not its position.
	for _, step := range [5]point{{0, 0}, {1, 0}, {0, 1}, {-1, 0}, {0, -1}} {
		if score, isNew := p.measure(p.best.add(step).clip(p.m.limits.low, p.m.limits.high)); isNew {
			p.score = score
		}
	}
}

// searchGrowing tries diamonds that become larger.
func (p *probe) searchGrowing() {
	low, high := p.m.limits.low, p.m.limits.high
	for size := 1; size <= p.m.diameter; size++ {
		c := p.best
		for i := max(0, c.y+size-high.y); i < min(size, high.x-c.x+1); i++ {
			p.try(point{c.x + i, c.y + size - i})
		}
		for i := max(0, c.x+size-high.x); i < min(size, c.y-low.y+1); i++ {
			p.try(point{c.x + size - i, c.y - i})
		}
		for i := max(0, -c.y+size+low.y); i < min(size, c.x-low.x+1); i++ {
			p.try(point{c.x - i, c.y - size + i})
		}
		for i := max(0, -c.x+size+low.x); i < min(size, high.y-c.y+1); i++ {
			p.try(point{c.x - size + i, c.y + i})
		}
		if p.best != c {
			size = 0
		}
	}
}

// minimum is a good position in [probe.searchAdaptive].
type minimum struct {
	position point
	score    int
	checked  bool // The neighbors of the position are in the map.
}

// searchAdaptive keeps several good positions, and tries the neighbors of each of them. The shape of the area thus adapts to
// the picture.
func (p *probe) searchAdaptive() {
	var storage [2 * mapSize]minimum
	minima := storage[:0]
	const half = 1 << (mapBits - 1)
	low, high := p.m.limits.low, p.m.limits.high
	for i, key := range p.m.positions {
		key += half + half<<mapBits
		if key&^(1<<(2*mapBits)-1) != p.m.generation {
			continue
		}
		v := point{int(key&(1<<mapBits-1)) - half, int(key>>mapBits&(1<<mapBits-1)) - half}
		if !v.inside(low, high) {
			continue
		}
		score := int(int32(p.m.scores[i]))
		if v != (point{}) {
			score += p.m.cost(v.scale(1<<p.shift), p.factor)
		}
		minima = append(minima, minimum{position: v, score: score})
	}
	avsort.Quick(minima, func(a, b minimum) int { return cmp.Compare(a.score, b.score) })
	count := -p.m.diameter
	for len(minima) < count {
		minima = append(minima, minimum{score: 256 * 256 * 256 * 64})
	}

	for i := 0; i < count; {
		c := &minima[i]
		if c.checked || !c.position.between(low, high) || !p.insertNeighbor(minima[:count], c.position) {
			c.checked = c.checked || c.position.between(low, high)
			i++
			continue
		}
		i = 0 // The list has a new position. Start again with the best one.
	}
	p.best, p.score = minima[0].position, minima[0].score
	if p.best.between(low, high) {
		// The last step needs the scores of the neighbors.
		center := p.best
		for _, step := range [4]point{{-1, 0}, {1, 0}, {0, -1}, {0, 1}} {
			p.try(center.add(step))
			center = p.best
		}
	}
}

// insertNeighbor measures the neighbors of a position until one of them is good enough for the list.
//
// Parameters:
//   - minima: the list in the order of the scores.
//   - center: the position.
func (p *probe) insertNeighbor(minima []minimum, center point) bool {
	for _, step := range [4]point{{-1, 0}, {1, 0}, {0, -1}, {0, 1}} {
		v := center.add(step)
		score, isNew := p.measure(v)
		if !isNew || score >= minima[len(minima)-1].score {
			continue
		}
		i := 0
		for score >= minima[i].score {
			i++
		}
		copy(minima[i+1:], minima[i:])
		minima[i] = minimum{position: v, score: score}
		return true
	}
	return false
}

// predictors has the vectors of the neighbors. They are good positions to start a search.
type predictors struct {
	left, top, topRight, median point
	previous                    point // The result of the search for a larger block.
}

// scaleVector changes the length of a vector.
//
// Parameters:
//   - v: the vector.
//   - scale: the new length, multiplied by 1<<16.
func scaleVector(v vector, scale int) point {
	return point{(int(v.x)*scale + 1<<15) >> 16, (int(v.y)*scale + 1<<15) >> 16}
}

// search finds the best position of a block in full pixels. It starts with predictors.
//
// Parameters:
//   - n: the vectors of the neighbors.
//   - table: the vectors of the previous picture, or of the first pass.
//   - scale: refer to [scaleVector].
func (p *probe) search(n *predictors, table []vector, scale int) {
	m, xy := p.m, p.xy
	if m.prePass {
		p.full, p.factor = &p.comparePre, m.penalty.pre
	}
	p.score = p.compare(p.full, point{}, point{})
	m.positions[0], m.scores[0] = m.generation, uint32(p.score)
	if p.kind == avutil.PictureB && !m.direct || p.options.has(flagMoveZero) {
		p.score += m.cost(point{}, p.factor)
	}

	if p.firstLine {
		p.try(n.left.shift(p.shift))
		p.tryLimited(scaleVector(table[xy], scale))
	} else {
		if p.score < (p.height*p.height*p.options.stillThreshold)>>8 && n.left == (point{}) && n.top == (point{}) && n.topRight == (point{}) {
			m.still = true
			return
		}
		center := n.median.shift(p.shift)
		p.try(center)
		for _, step := range [4]point{{0, -1}, {0, 1}, {-1, 0}, {1, 0}} {
			p.tryLimited(center.add(step))
		}
		p.tryLimited(scaleVector(table[xy], scale))
		p.try(n.left.shift(p.shift))
		p.try(n.top.shift(p.shift))
		p.try(n.topRight.shift(p.shift))
	}
	if p.score > p.height*p.height*4 {
		// Also try the neighbors that have no vector in this picture.
		if m.prePass {
			p.tryLimited(scaleVector(table[xy-1], scale))
			if !p.firstLine {
				p.tryLimited(scaleVector(table[xy-p.mbStride], scale))
			}
		} else {
			p.tryNext(table, scale)
		}
	}
	if count := p.options.predictors; count > 0 {
		for y := max(0, p.mbY-count); y < min(p.mbHeight, p.mbY+count+1); y++ {
			for x := max(0, p.mbX-count); x < min(p.mbWidth, p.mbX+count+1); x++ {
				// FFmpeg uses the vector of a different macroblock here.
				v := scaleVector(table[p.mbIndex(x+1, y+1)], scale)
				if v.inside(m.limits.low, m.limits.high) {
					p.try(v)
				}
			}
		}
	}
	p.refineSearch()
}

// tryNext tries the vectors of the macroblocks to the right and below. The parameters are the same as for [probe.search].
func (p *probe) tryNext(table []vector, scale int) {
	p.tryLimited(scaleVector(table[p.xy+1], scale))
	if p.mbY+1 < p.endY {
		p.tryLimited(scaleVector(table[p.xy+p.mbStride], scale))
	}
}

// searchPart finds the best position of a part of a macroblock. The parameters are the same as for [probe.search].
func (p *probe) searchPart(n *predictors, table []vector, scale int) {
	p.score = 1000000
	last := scaleVector(table[p.xy], scale)
	if p.firstLine {
		p.try(n.left.shift(p.shift))
		p.tryLimited(last)
		p.try(n.previous.shift(p.shift))
	} else {
		p.try(n.previous.shift(p.shift))
		p.try(n.median.shift(p.shift))
		p.try(n.left.shift(p.shift))
		p.try(n.top.shift(p.shift))
		p.try(n.topRight.shift(p.shift))
		p.tryLimited(last)
	}
	if p.score > 64*4 {
		p.tryNext(table, scale)
	}
	p.refineSearch()
}

// finish changes the best position from full pixels to the unit of the format.
func (p *probe) finish() {
	if p.m.still {
		p.best = point{}
		return
	}
	// A call through a variable would put each probe on the heap.
	switch {
	case p.family == familyH261:
		finishFull(p)
	case p.quarter:
		finishQuarter(p)
	case p.m.onlySAD:
		finishHalfSAD(p)
	default:
		finishHalf(p)
	}
}

// compareAgain measures the best position again if the last step uses a different method.
func (p *probe) compareAgain() {
	if p.options.compareFull == p.options.compareSub {
		return
	}
	p.score = p.compare(&p.compareSub, p.best, point{})
	if p.best != (point{}) || p.size > 0 {
		p.score += p.m.cost(p.best.scale(1<<p.shift), p.m.penalty.sub)
	}
}

// halfOrder returns the half pixels around a position to try. The scores of the four neighbors select them.
//
// Parameters:
//   - top, left, right, bottom: the scores.
func halfOrder(top, left, right, bottom int) [5]point {
	side := 1
	if left <= right {
		side = -1
	}
	// Compare the two corners at the end of each diagonal.
	other := func(a, b int) point { // This is the corner at the side of the lower scores.
		if a <= b {
			return point{0, -1}
		}
		return point{0, 1}
	}
	if top <= bottom {
		corner := other(top+right, bottom+left)
		if corner.x = -corner.y; side > 0 {
			corner = other(top+left, bottom+right)
			corner.x = corner.y
		}
		return [5]point{{0, -1}, {side, -1}, corner, {side, 0}, {}}
	}
	corner := other(top+left, bottom+right)
	if corner.x = corner.y; side > 0 {
		corner = other(top+right, bottom+left)
		corner.x = -corner.y
	}
	return [5]point{corner, {side, 0}, {side, 1}, {0, 1}, {}}
}

// finishFull is for formats without vectors for half pixels.
func finishFull(p *probe) { p.best = p.best.scale(2) }

// finishHalf finds the best half pixel around the best position.
func finishHalf(p *probe) {
	p.compareAgain()
	p.tryHalves(p.m.penalty.full, point{}, func(v, part point) int { return p.compare(&p.compareSub, v, part) })
}

// finishHalfSAD does the same as [finishHalf], but it is faster. All steps of the search must use the sum of the absolute
// differences.
func finishHalfSAD(p *probe) {
	stride := p.m.stride[0]
	block, target := p.m.source[p.source].pixels(0, 0), &p.m.target[p.target]
	// FFmpeg adds the prediction to the vector here, but subtracts it at all other locations.
	p.tryHalves(0, p.m.predicted.scale(2), func(v, part point) int {
		return halfSADs[p.size][part.x+part.y*2].Best(block, target.pixels(0, v.x+v.y*stride), stride, p.height)
	})
}

// tryHalves tries the half pixels around the best position.
//
// Parameters:
//   - factor: the cost of a bit when the function selects the half pixels.
//   - offset: the function adds this value to a vector before it calculates the cost of a half pixel.
//   - compare: compares the block with a position. The parameters are the full pixels and the part of a pixel.
func (p *probe) tryHalves(factor int, offset point, compare func(v, part point) int) {
	center := p.best.scale(2)
	if !p.best.between(p.m.limits.low, p.m.limits.high) {
		p.best = center
		return
	}
	var scores [4]int
	for i, step := range neighbors {
		scores[i] = p.scoreAt(p.best.add(step)) + p.m.cost(center.add(step.scale(2)), factor)
	}
	p.best = center
	for _, step := range halfOrder(scores[1], scores[0], scores[2], scores[3]) {
		if step == (point{}) {
			break
		}
		v := center.add(step)
		score := compare(v.shift(1), point{v.x & 1, v.y & 1}) + p.m.cost(v.add(offset), p.m.penalty.sub)
		if score < p.score {
			p.best, p.score = v, score
		}
	}
}

// finishNone keeps the full pixels.
func finishNone(p *probe) { p.best = p.best.scale(2) }

// quarterCandidates has the best quarters of a pixel in the estimate of [finishQuarter].
type quarterCandidates struct {
	scores    [8]int
	positions [8]point
}

// insert adds a position if it is one of the best eight.
//
// Parameters:
//   - v: the position.
//   - score: the estimated score.
func (q *quarterCandidates) insert(v point, score int) {
	for i := range q.scores {
		if score < q.scores[i] {
			copy(q.scores[i+1:], q.scores[i:])
			copy(q.positions[i+1:], q.positions[i:])
			q.scores[i], q.positions[i] = score, v
			return
		}
	}
}

// finishQuarter finds the best quarter of a pixel around the best position. It estimates the score of each quarter from the
// scores of the full pixels, and measures only the best ones.
func finishQuarter(p *probe) {
	p.compareAgain()
	center := p.best.scale(4)
	if !p.best.between(p.m.limits.low, p.m.limits.high) {
		p.best = center
		return
	}
	c := p.best
	at := func(x, y int) int { return p.scoreAt(c.add(point{x, y})) }
	middle, left, right, top, bottom := at(0, 0), at(-1, 0), at(1, 0), at(0, -1), at(0, 1)

	var estimate func(x, y int) int
	unit := 1 // The scale of the estimate.
	if p.m.diameter >= 2 {
		topLeft, bottomLeft, topRight, bottomRight := at(-1, -1), at(-1, 1), at(1, -1), at(1, 1)
		row := func(x, l, m, r int) int { return x*x*(r+l-2*m) + 4*x*(r-l) + 32*m }
		estimate = func(x, y int) int {
			t, m, b := row(x, topLeft, top, topRight), row(x, left, middle, right), row(x, bottomLeft, bottom, bottomRight)
			return (y*y*(b+t-2*m) + 4*y*(b-t) + 32*m + 512) >> 10
		}
	} else {
		unit = 32
		corner := at(-1, -1)
		if diagonal := c.add(point{-1, -1}); !p.isKnown(diagonal) {
			corner = p.compare(&p.compareQuarter, diagonal, point{})
		}
		x1, x2 := 4*(right-left), right+left-2*middle
		y1, y2 := 4*(bottom-top), bottom+top-2*middle
		xy := 2*corner + (x1+y1)/4 - (x2 + y2) - 2*middle
		estimate = func(x, y int) int { return x*y*xy + x*x*x2 + y*y*y2 + x*x1 + y*y1 + 32*middle }
	}

	var best quarterCandidates
	for i := range best.scores {
		best.scores[i] = 0x40404040
	}
	for y := -3; y <= 3; y++ {
		for x := -3; x <= 3; x++ {
			if x|y != 0 {
				v := center.add(point{x, y})
				best.insert(v, estimate(x, y)+unit*p.m.cost(v, p.m.penalty.sub))
			}
		}
	}
	p.best = center
	for _, v := range best.positions[:min(max(p.options.subQuality, 0), 8)] {
		score := p.compare(&p.compareQuarter, v.shift(2), point{v.x & 3, v.y & 3}) + p.m.cost(v, p.m.penalty.sub)
		if score < p.score {
			p.best, p.score = v, score
		}
	}
}

// measureFinal compares the best position with the method that selects the type of the macroblock.
//
// Parameters:
//   - v: the vector in the unit of the format.
func (p *probe) measureFinal(v point) int {
	mask := 1<<p.shift - 1
	score := p.compare(&p.compareFinal, v.shift(p.shift), point{v.x & mask, v.y & mask})
	if v != (point{}) || p.size > 0 {
		score += p.m.cost(v, p.m.penalty.final)
	}
	return score
}

// noScore is the score of a type that is not possible.
const noScore = math.MaxInt32
