// Package elbg finds the best small set of vectors for a large number of vectors.
// Copyright (c) 2007 Vitor Sessak <vitor1001@gmail.com>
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

// Ported to Go from libavcodec/elbg.c in FFmpeg 9.1.

package elbg

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/lfg"
)

// Codebook replaces vectors with a small set of vectors, the entries. It uses the enhanced LBG algorithm of Patane and Russo.
//
// The algorithm divides the points into cells. A cell has all points that are nearest to one entry. Then each entry moves to the mean
// value of its cell. The algorithm also moves entries from the cells that have a small error to the cells that have a large error.
type Codebook struct {
	Entries []int32 // The entries, one after the other. Their number is len(Entries) / Dimension.
	Nearest []int32 // For each point, the index of the nearest entry.

	dimension int
	random    *lfg.Generator
	points    []int32
	samples   []int32 // A part of the points.

	errorSum int64
	first    []int32 // For each cell, the first point, or -1.
	next     []int32 // For each point, the next point of its cell, or -1.
	errors   []int32 // For each cell, the sum of the squared distances to the entry. The largest number stands for all larger numbers.
	shares   []int32 // For each cell, the sum of the large errors up to this cell.
	sizes    []int32 // For each cell, the number of points.
}

// New makes a codebook.
//
// Parameters:
//   - entries: the number of entries.
//   - dimension: the number of values in a vector.
//   - random: supplies the random numbers. The numbers select the cells that get a second entry.
func New(entries, dimension int, random *lfg.Generator) *Codebook {
	return &Codebook{
		Entries: make([]int32, entries*dimension), dimension: dimension, random: random,
		first: make([]int32, entries), errors: make([]int32, entries), shares: make([]int32, entries), sizes: make([]int32, entries),
	}
}

// Find calculates the entries and the list Nearest.
//
// Parameters:
//   - points: the vectors, one after the other.
//   - steps: the largest number of steps.
func (c *Codebook) Find(points []int32, steps int) {
	count := len(points) / c.dimension
	if len(c.next) < count {
		c.next, c.Nearest = make([]int32, count), make([]int32, count)
	}
	c.Nearest = c.Nearest[:count]
	if len(c.samples) < len(points)/7 {
		c.samples = make([]int32, len(points)/7)
	}
	c.start(points, c.samples, steps)
	c.improve(points, steps)
}

// start calculates the first entries. If there are many points, it uses the result for a part of the points.
//
// Parameters:
//   - points: the vectors.
//   - samples: the memory for a part of the points.
//   - steps: refer to Find.
func (c *Codebook) start(points, samples []int32, steps int) {
	const prime = 433494437 // The multiples of the prime number select the points in an irregular sequence.
	size := c.dimension
	count, dst := len(points)/size, c.Entries
	many := count > 24*len(c.first)
	if many {
		dst = samples[:count/8*size]
	}
	for i := range len(dst) / size {
		copy(dst[i*size:][:size], points[i*prime%count*size:])
	}
	if many {
		c.start(dst, samples[len(dst):], 2*steps)
		c.improve(dst, 2*steps)
	}
}

// improve does steps of the algorithm until the result does not become much better.
//
// Parameters:
//   - points: the vectors.
//   - steps: the largest number of steps.
func (c *Codebook) improve(points []int32, steps int) {
	c.points = points
	last := int64(math.MaxInt64)
	for {
		c.divide()
		c.moveEntries()
		c.center()
		if float64(last-c.errorSum) <= 0.1*float64(c.errorSum) || steps <= 1 {
			return
		}
		last = c.errorSum
		steps--
	}
}

// divide finds the nearest entry of each point.
func (c *Codebook) divide() {
	c.errorSum = 0
	clear(c.errors)
	for i := range c.first {
		c.first[i] = -1
	}
	best := 0
	for i := range len(c.points) / c.dimension {
		point := c.vector(c.points, i)
		// Two adjacent points often have the same entry. Thus the search starts with this entry.
		lowest := squaredDistance(point, c.vector(c.Entries, best), math.MaxInt32)
		if c.dimension == 4 {
			best, lowest = nearest4([4]int32(point), c.Entries, best, lowest)
		} else {
			for j := range c.first {
				if d := squaredDistance(point, c.vector(c.Entries, j), lowest); d < lowest {
					best, lowest = j, d
				}
			}
		}
		c.Nearest[i] = int32(best)
		c.errorSum += int64(lowest)
		c.errors[best] = addLimited(c.errors[best], lowest)
		c.next[i], c.first[best] = c.first[best], int32(i)
	}
}

// nearest4 finds the nearest entry for a vector with four values.
//
// Parameters:
//   - point: the vector.
//   - entries: the entries.
//   - best: the index of the best known entry.
//   - lowest: the squared distance to this entry.
func nearest4(point [4]int32, entries []int32, best int, lowest int32) (index int, distance int32) {
	for j := 0; len(entries) >= 4; j++ {
		a, b, c, d := point[0]-entries[0], point[1]-entries[1], point[2]-entries[2], point[3]-entries[3]
		if sum := a*a + b*b + c*c + d*d; sum < lowest {
			best, lowest = j, sum
		}
		entries = entries[4:]
	}
	return best, lowest
}

// center moves each entry to the mean value of its cell.
func (c *Codebook) center() {
	clear(c.sizes)
	clear(c.Entries)
	for i, cell := range c.Nearest[:len(c.points)/c.dimension] {
		c.sizes[cell]++
		addVector(c.vector(c.Entries, int(cell)), c.vector(c.points, i))
	}
	for i, size := range c.sizes {
		divideVector(c.vector(c.Entries, i), size)
	}
}

// vector returns one vector of a list.
//
// Parameters:
//   - list: the vectors, one after the other.
//   - index: the index of the vector.
func (c *Codebook) vector(list []int32, index int) []int32 {
	return list[index*c.dimension:][:c.dimension:c.dimension]
}

// cell calls a function for each point of a cell.
//
// Parameters:
//   - index: the index of the cell.
//   - f: the function. It gets the vector of the point.
func (c *Codebook) cell(index int, f func(point []int32)) {
	for i := c.first[index]; i >= 0; i = c.next[i] {
		f(c.vector(c.points, int(i)))
	}
}

// sumErrors calculates the list shares.
func (c *Codebook) sumErrors() {
	sum := int64(0)
	for i, v := range c.errors {
		if int64(len(c.errors))*int64(v) > c.errorSum {
			sum += int64(v)
		}
		c.shares[i] = int32(min(sum, math.MaxInt32))
	}
}

// moveEntries looks for entries with a small error. If the error becomes smaller, such an entry moves to a cell with a large error.
func (c *Codebook) moveEntries() {
	c.sumErrors()
	last := len(c.first) - 1
	for low := range c.first {
		if int64(last+1)*int64(c.errors[low]) >= c.errorSum {
			continue
		}
		if c.shares[last] == 0 {
			return
		}
		high, near := c.randomCell(), c.nearestEntry(low)
		if high != low && high != near {
			c.tryMove(low, high, near)
		}
	}
}

// randomCell selects a cell with a large error. The probability agrees with the error.
func (c *Codebook) randomCell() int {
	total := uint64(c.shares[len(c.shares)-1])
	r := uint64(c.random.Next())
	if total == math.MaxInt32 {
		r = uint64(c.random.Next()) + r<<32
	}
	r = r%total + 1
	i := 0
	for uint64(c.shares[i]) < r {
		i++
	}
	return i
}

// nearestEntry returns the entry that is nearest to a different entry.
//
// Parameters:
//   - index: the index of the different entry.
func (c *Codebook) nearestEntry(index int) (best int) {
	lowest := int32(math.MaxInt32)
	for i := range c.first {
		if i == index {
			continue
		}
		if d := squaredDistance(c.vector(c.Entries, i), c.vector(c.Entries, index), lowest); d < lowest {
			best, lowest = i, d
		}
	}
	return best
}

// tryMove joins two cells and divides a third cell into two. If the error does not become smaller, the function changes nothing.
//
// Parameters:
//   - low: the cell whose entry moves.
//   - high: the cell to divide.
//   - near: the cell that gets the points of the cell low.
func (c *Codebook) tryMove(low, high, near int) {
	old := int64(c.errors[low]) + int64(c.errors[high]) + int64(c.errors[near])

	joined, count := make([]int32, c.dimension), int32(0)
	for _, index := range [2]int{low, near} {
		c.cell(index, func(point []int32) {
			count++
			addVector(joined, point)
		})
	}
	divideVector(joined, count)
	joinedError := addLimited(c.cellError(joined, low), c.cellError(joined, near))

	halves := c.halves(high)
	errors := c.centerHalves(&halves, high)
	sum := int64(addLimited(joinedError, addLimited(errors[0], errors[1])))
	if old <= sum {
		return
	}
	c.shiftPoints(low, high, near, &halves)
	c.errorSum += sum - old
	for i, index := range [3]int{low, high, near} {
		c.errors[index] = [3]int32{errors[0], errors[1], joinedError}[i]
		for j := c.first[index]; j >= 0; j = c.next[j] {
			c.Nearest[j] = int32(index)
		}
	}
	c.sumErrors()
}

// cellError returns the sum of the squared distances between a vector and the points of a cell.
//
// Parameters:
//   - center: the vector.
//   - index: the index of the cell.
func (c *Codebook) cellError(center []int32, index int) (sum int32) {
	c.cell(index, func(point []int32) { sum = addLimited(sum, squaredDistance(center, point, math.MaxInt32)) })
	return sum
}

// halves returns two vectors in a cell. They are at one third and at two thirds of the range of the values.
//
// Parameters:
//   - index: the index of the cell.
func (c *Codebook) halves(index int) (halves [2][]int32) {
	low, high := make([]int32, c.dimension), make([]int32, c.dimension)
	for i := range low {
		low[i] = math.MaxInt32
	}
	c.cell(index, func(point []int32) {
		for i, v := range point {
			low[i], high[i] = min(low[i], v), max(high[i], v)
		}
	})
	for i, v := range low {
		size := high[i] - v
		low[i], high[i] = v+size/3, v+2*size/3
	}
	return [2][]int32{low, high}
}

// centerHalves does one step of the usual LBG algorithm for the two halves of a cell. The result is the error of each half.
//
// Parameters:
//   - halves: the vectors of the halves. The function moves them.
//   - index: the index of the cell.
func (c *Codebook) centerHalves(halves *[2][]int32, index int) (errors [2]int32) {
	sums, counts := [2][]int32{make([]int32, c.dimension), make([]int32, c.dimension)}, [2]int32{}
	c.cell(index, func(point []int32) {
		half := 0
		if squaredDistance(halves[0], point, math.MaxInt32) >= squaredDistance(halves[1], point, math.MaxInt32) {
			half = 1
		}
		counts[half]++
		addVector(sums[half], point)
	})
	for i := range halves {
		divideVector(sums[i], counts[i])
		halves[i] = sums[i]
	}
	c.cell(index, func(point []int32) {
		first, second := squaredDistance(halves[0], point, math.MaxInt32), squaredDistance(halves[1], point, math.MaxInt32)
		if first > second {
			errors[1] = addLimited(errors[1], second)
		} else {
			errors[0] = addLimited(errors[0], first)
		}
	})
	return errors
}

// shiftPoints moves the points between the cells for tryMove.
//
// Parameters:
//   - low, high, near: refer to tryMove.
//   - halves: the new entries for the cells low and high.
func (c *Codebook) shiftPoints(low, high, near int, halves *[2][]int32) {
	end := &c.first[near]
	for *end >= 0 {
		end = &c.next[*end]
	}
	*end = c.first[low]
	i := c.first[high]
	c.first[low], c.first[high] = -1, -1
	for i >= 0 {
		point, next, index := c.vector(c.points, int(i)), c.next[i], low
		if squaredDistance(point, halves[0], math.MaxInt32) > squaredDistance(point, halves[1], math.MaxInt32) {
			index = high
		}
		c.next[i], c.first[index] = c.first[index], i
		i = next
	}
}

// squaredDistance returns the squared distance between two vectors, or a limit if the distance is larger.
//
// Parameters:
//   - a, b: the vectors.
//   - limit: the limit.
func squaredDistance(a, b []int32, limit int32) int32 {
	sum := int64(0)
	b = b[:len(a)]
	for i, v := range a {
		d := int64(v - b[i])
		if sum += d * d; sum >= int64(limit) {
			return limit
		}
	}
	return int32(sum)
}

// addLimited adds two positive numbers. If the sum is too large, the result is the largest number.
//
// Parameters:
//   - a, b: the numbers.
func addLimited(a, b int32) int32 { return int32(min(int64(a)+int64(b), math.MaxInt32)) }

// addVector adds a vector to a second vector.
//
// Parameters:
//   - sum: the second vector.
//   - v: the vector.
func addVector(sum, v []int32) {
	v = v[:len(sum)]
	for i := range sum {
		sum[i] += v[i]
	}
}

// divideVector divides a vector and rounds the values to the nearest integer. It does nothing if the divisor is 0 or 1.
//
// Parameters:
//   - v: the vector.
//   - divisor: the divisor.
func divideVector(v []int32, divisor int32) {
	if divisor <= 1 {
		return
	}
	for i := range v {
		if v[i] >= 0 {
			v[i] = (v[i] + divisor>>1) / divisor
		} else {
			v[i] = (v[i] - divisor>>1) / divisor
		}
	}
}
