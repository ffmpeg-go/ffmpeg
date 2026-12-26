// The estimation of the movement between two pictures.
// Copyright (c) 2016 Davinder Singh (DSM_)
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

// Ported to Go from libavfilter/motion_estimation.c and libavfilter/vf_mestimate.c in FFmpeg 9.1.

package picture

import (
	"math/bits"

	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// position is the position of a block, or a movement.
type position struct{ x, y int }

// add returns the sum of two positions.
//
// Parameters:
//   - b: the second position.
func (a position) add(b position) position { return position{a.x + b.x, a.y + b.y} }

// subtract returns the difference of two positions.
//
// Parameters:
//   - b: the position to subtract.
func (a position) subtract(b position) position { return position{a.x - b.x, a.y - b.y} }

// scale multiplies a position.
//
// Parameters:
//   - factor: the factor.
func (a position) scale(factor int) position { return position{a.x * factor, a.y * factor} }

// These are the shapes that the search methods use.
var (
	searchSquare     = []position{{0, -1}, {0, 1}, {-1, 0}, {1, 0}, {-1, -1}, {-1, 1}, {1, -1}, {1, 1}}
	searchCross      = []position{{-1, 0}, {0, -1}, {1, 0}, {0, 1}}
	searchDiamond    = []position{{-2, 0}, {-1, -1}, {0, -2}, {1, -1}, {2, 0}, {1, 1}, {0, 2}, {-1, 1}}
	searchHexagon    = []position{{-2, 0}, {-1, -2}, {-1, 2}, {1, -2}, {1, 2}, {2, 0}}
	searchBigHexagon = []position{
		{-4, -1}, {-4, 0}, {-4, 1}, {-4, 2}, {4, -2}, {4, -1}, {4, 0}, {4, 1}, {4, 2}, {-2, 3}, {0, 4}, {2, 3}, {-2, -3}, {0, -4}, {2, -3},
	}
)

// searchMethods contains the methods for the estimation of the movement. Each one looks for the block of the other picture that is the most
// similar to a block of this picture. The numbers are the numbers of FFmpeg.
var searchMethods = map[int]func(s *motionSearch){
	1: (*motionSearch).everywhere,
	2: func(s *motionSearch) { s.inSteps(searchSquare, (s.reach+1)/2, false) },
	3: func(s *motionSearch) { s.inSteps(searchCross, (s.reach+1)/2, true) },
	4: (*motionSearch).inNewSteps,
	5: func(s *motionSearch) { s.inSteps(searchSquare, 2, true) },
	6: func(s *motionSearch) { s.alongShape(searchDiamond) },
	7: func(s *motionSearch) { s.alongShape(searchHexagon) },
	8: (*motionSearch).inZones,
	9: (*motionSearch).inHexagons,
}

// searchNames contains the names of the methods.
var searchNames = map[string]int{"esa": 1, "tss": 2, "tdls": 3, "ntss": 4, "fss": 5, "ds": 6, "hexbs": 7, "epzs": 8, "umh": 9}

// These methods use the movement of other blocks.
const (
	searchZones    = 8
	searchHexagons = 9
)

// motionSearch looks for the movement of a block.
type motionSearch struct {
	size  int      // The width and the height of a block. It is a power of two.
	reach int      // The largest distance of the search in each direction.
	last  position // The position of the last block in the picture. It is also the limit for a movement.
	// difference compares a block of this picture with a block of the other picture. If the result is not smaller than the limit, it can be
	// any number that is not smaller.
	difference func(block, other position, limit uint64) uint64

	guess      position   // The most probable movement.
	near, more []position // Other probable movements. The method "umh" does not use the second list.

	block     position // The block.
	low, high position // The limits for the result.
	best      position
	cost      uint64 // The difference for the best position.
}

// newMotionSearch returns a search for the pictures of a video.
//
// Parameters:
//   - width, height: the size of the pictures.
//   - size: the smallest width of a block. The search uses the next power of two.
//   - reach: the largest distance of the search.
func newMotionSearch(width, height, size, reach int) *motionSearch {
	size = 1 << bits.Len(uint(size-1))
	return &motionSearch{size: size, reach: reach, last: position{(width/size - 1) * size, (height/size - 1) * size}}
}

// compare selects the two pictures.
//
// Parameters:
//   - current, other: the first planes of the pictures.
func (s *motionSearch) compare(current, other pixels.RowSet) {
	s.difference = func(block, position position, limit uint64) uint64 {
		return compareBlocks(current, other, block, position, s.size, limit)
	}
}

// find returns the position in the other picture that is the most similar to a block.
//
// Parameters:
//   - block: the position of the block.
//   - method: one of [searchMethods].
func (s *motionSearch) find(block position, method func(s *motionSearch)) position {
	s.block, s.best, s.cost = block, block, 1<<64-1
	s.low = position{max(0, block.x-s.reach), max(0, block.y-s.reach)}
	s.high = position{min(block.x+s.reach, s.last.x), min(block.y+s.reach, s.last.y)}
	method(s)
	return s.best
}

// start compares the block with the block at the same position. The result is true if they are equal.
func (s *motionSearch) start() bool {
	s.cost = s.difference(s.block, s.block, s.cost)
	return s.cost == 0
}

// try compares the block with a position.
//
// Parameters:
//   - p: the position. The function ignores a position that is not in the limits.
func (s *motionSearch) try(p position) {
	if p.x < s.low.x || p.x > s.high.x || p.y < s.low.y || p.y > s.high.y {
		return
	}
	if cost := s.difference(s.block, p, s.cost); cost < s.cost {
		s.cost, s.best = cost, p
	}
}

// tryShape compares the block with the positions of a shape.
//
// Parameters:
//   - center: the center of the shape.
//   - shape: the positions.
//   - factor: the size of the shape.
func (s *motionSearch) tryShape(center position, shape []position, factor int) {
	for _, p := range shape {
		s.try(center.add(p.scale(factor)))
	}
}

// follow moves a shape to the best position until the center is the best position.
//
// Parameters:
//   - shape: the positions.
func (s *motionSearch) follow(shape []position) {
	for {
		center := s.best
		s.tryShape(center, shape, 1)
		if center == s.best {
			return
		}
	}
}

// everywhere examines all positions.
func (s *motionSearch) everywhere() {
	if s.start() {
		return
	}
	for y := s.low.y; y <= s.high.y; y++ {
		for x := s.low.x; x <= s.high.x; x++ {
			s.try(position{x, y})
		}
	}
}

// inSteps uses a shape that becomes smaller.
//
// Parameters:
//   - shape: the shape.
//   - step: the size of the shape at the start.
//   - stay: use the same size again if the center is not the best position.
func (s *motionSearch) inSteps(shape []position, step int, stay bool) {
	if s.start() {
		return
	}
	for step > 0 {
		center := s.best
		s.tryShape(center, shape, step)
		if !stay || center == s.best {
			step /= 2
		}
	}
}

// inNewSteps is a version of inSteps that stops early if the movement is small.
func (s *motionSearch) inNewSteps() {
	if s.start() {
		return
	}
	step := (s.reach + 1) / 2
	s.tryShape(s.block, searchSquare, step)
	s.tryShape(s.block, searchSquare, 1)
	if s.best == s.block {
		return
	}
	if d := s.best.subtract(s.block); max(d.x, -d.x) <= 1 && max(d.y, -d.y) <= 1 {
		s.tryShape(s.best, searchSquare, 1)
		return
	}
	for step /= 2; step > 0; step /= 2 {
		s.tryShape(s.best, searchSquare, step)
	}
}

// alongShape moves a shape to the best position. Then it examines the adjacent positions.
//
// Parameters:
//   - shape: the shape.
func (s *motionSearch) alongShape(shape []position) {
	if s.start() {
		return
	}
	s.follow(shape)
	s.tryShape(s.best, searchCross, 1)
}

// tryGuesses examines the movements of other blocks.
func (s *motionSearch) tryGuesses() {
	s.try(s.block.add(s.guess))
	for _, list := range [2][]position{s.near, s.more} {
		s.tryShape(s.block, list, 1)
	}
}

// inZones is the method "enhanced predictive zonal search".
func (s *motionSearch) inZones() {
	s.tryGuesses()
	s.follow(searchCross)
}

// inHexagons is the method "uneven multi-hexagon search".
func (s *motionSearch) inHexagons() {
	s.tryGuesses()
	center := s.best
	for d := 1; d <= s.reach; d += 2 {
		s.try(position{center.x - d, center.y})
		s.try(position{center.x + d, center.y})
		if d <= s.reach/2 {
			s.try(position{center.x, center.y - d})
			s.try(position{center.x, center.y + d})
		}
	}
	center = s.best
	for y := center.y - 2; y <= center.y+2; y++ {
		for x := center.x - 2; x <= center.x+2; x++ {
			s.try(position{x, y})
		}
	}
	center = s.best
	for d := 1; d <= s.reach/4; d++ {
		s.tryShape(center, searchBigHexagon, d)
	}
	s.follow(searchHexagon)
	s.tryShape(s.best, searchCross, 1)
}

// motionTable contains the movement of each block of a picture.
type motionTable struct {
	columns, rows int
	moves         []position
}

// newMotionTable returns a table without movement.
//
// Parameters:
//   - columns, rows: the number of blocks in the two directions.
func newMotionTable(columns, rows int) motionTable {
	return motionTable{columns, rows, make([]position, columns*rows)}
}

// at returns a pointer to the movement of a block. It is nil if the block is not in the picture.
//
// Parameters:
//   - x, y: the indexes of the block.
func (t *motionTable) at(x, y int) *position {
	if x < 0 || y < 0 || x >= t.columns || y >= t.rows {
		return nil
	}
	return &t.moves[y*t.columns+x]
}

// guessFromPicture collects the movements of the adjacent blocks for the methods that use them.
//
// Parameters:
//   - table: the movements of this picture. The blocks before this block must be ready.
//   - x, y: the indexes of the block.
//   - replace: use the block at the top left if there is no block at the top right.
func (s *motionSearch) guessFromPicture(table *motionTable, x, y int, replace bool) {
	s.near, s.more = append(s.near[:0], position{}), s.more[:0]
	corner := table.at(x+1, y-1)
	if replace && corner == nil {
		corner = table.at(x-1, y-1)
	}
	for _, move := range [3]*position{table.at(x-1, y), table.at(x, y-1), corner} {
		if move != nil {
			s.near = append(s.near, *move)
		}
	}
	switch n := s.near; len(n) {
	case 4:
		s.guess = position{middleOf(n[1].x, n[2].x, n[3].x), middleOf(n[1].y, n[2].y, n[3].y)}
	case 3:
		s.guess = position{middleOf(0, n[1].x, n[2].x), middleOf(0, n[1].y, n[2].y)}
	default:
		s.guess = n[len(n)-1]
	}
}

// guessFromHistory collects the movements in the pictures before this picture.
//
// Parameters:
//   - last, secondLast: the movements of the last two pictures.
//   - x, y: the indexes of the block.
func (s *motionSearch) guessFromHistory(last, secondLast *motionTable, x, y int) {
	move := *last.at(x, y)
	s.near = append(s.near, move)
	s.more = append(s.more, move.scale(2).subtract(*secondLast.at(x, y)))
	for _, adjacent := range [4]*position{last.at(x-1, y), last.at(x, y-1), last.at(x+1, y), last.at(x, y+1)} {
		if adjacent != nil {
			s.more = append(s.more, *adjacent)
		}
	}
}

// middleOf returns the number in the middle.
//
// Parameters:
//   - a, b, c: the numbers.
func middleOf(a, b, c int) int { return max(min(a, b), min(max(a, b), c)) }

// compareBlocks returns the sum of the absolute differences of two square blocks. If the sum is not smaller than the limit, the result can be
// any number that is not smaller than the limit.
//
// Parameters:
//   - first, second: the pictures.
//   - a, b: the positions of the blocks in the pictures.
//   - size: the width of the blocks. It must be a power of two.
//   - limit: the limit.
func compareBlocks(first, second pixels.RowSet, a, b position, size int, limit uint64) uint64 {
	difference := blockDifference.Best
	if size < 8 {
		difference = blockDifferencePlain // The versions with vectors use 8 pixels or more.
	}
	return difference(first.Data[a.y*first.Stride+a.x:], second.Data[b.y*second.Stride+b.x:], first.Stride, second.Stride, size, limit)
}

// blockDifference is the function [blockDifferencePlain].
var blockDifference = kernel.New(blockDifferencePlain)

// blockDifferencePlain returns the sum of the absolute differences of two square blocks. It stops if the sum is not smaller than the limit.
//
// Parameters:
//   - a, b: the pictures. They start at the first pixel of the blocks.
//   - strideA, strideB: the distances between two rows.
//   - size: the width of the blocks.
//   - limit: the limit.
func blockDifferencePlain(a, b []uint8, strideA, strideB, size int, limit uint64) (sum uint64) {
	for y := range size {
		if sum += rowDifference(a[y*strideA:][:size], b[y*strideB:][:size]); sum >= limit {
			break
		}
	}
	return sum
}

// rowDifference returns the sum of the absolute differences of two rows.
//
// Parameters:
//   - a, b: the rows.
func rowDifference(a, b []uint8) (sum uint64) {
	b = b[:len(a)]
	for i, v := range a {
		sum += uint64(max(v, b[i]) - min(v, b[i]))
	}
	return sum
}
