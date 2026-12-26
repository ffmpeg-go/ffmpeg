// FLAC audio encoder
// Copyright (c) 2006  Justin Ruggles <justin.ruggles@gmail.com>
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

// Ported to Go from libavcodec/flacenc.c in FFmpeg 9.1.

package flac

import (
	"iter"
	"math"
	"math/bits"
	"slices"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/lpc"
)

// channelKind is the method to store a channel.
type channelKind int

// These are the values of [channelKind]. The numbers are the codes in the stream.
const (
	constant channelKind = 0  // All samples are the same.
	verbatim channelKind = 1  // No compression.
	fixed    channelKind = 8  // A prediction with a constant filter.
	filtered channelKind = 32 // A prediction with a filter that is in the stream.
)

// maxPartitions is the largest number of parts of the residual that have their own parameter.
const maxPartitions = 1 << maxPartitionOrder

// riceCode contains the parameters for the code of the residual.
type riceCode struct {
	order      int // There are 1<<order partitions.
	parameters [maxPartitions]int
}

// channel is a channel of one frame.
type channel struct {
	samples  []int32
	residual []int32
	size     int // The number of bits in a sample.
	zeros    int // The number of bits that are zero at the end of all samples, and that are not in the stream.

	kind   channelKind
	order  int // The number of coefficients.
	filter [lpc.MaxOrder]int32
	shift  int

	longRice bool // The parameters for the residual have 5 bits and not 4.
	rice     riceCode
	unsigned []uint32                // The residual without signs.
	sums     [][maxPartitions]uint64 // The sum of each partition. If the calculation is exact, there is one row for each parameter.
}

// reset prepares a channel for a new frame.
//
// Parameters:
//   - count: the number of samples.
//   - size: the number of bits in a sample.
func (c *channel) reset(count, size int) {
	c.samples = slices.Grow(c.samples[:0], count)[:count]
	c.residual = slices.Grow(c.residual[:0], count)[:count]
	c.unsigned = slices.Grow(c.unsigned[:0], count)[:count]
	c.size, c.zeros, c.longRice = size, 0, size > 16
}

// code returns the code for the type of the channel.
func (c *channel) code() int {
	switch c.kind {
	case fixed:
		return int(fixed) | c.order
	case filtered:
		return int(filtered) | (c.order - 1)
	}
	return int(c.kind)
}

// riceBits returns the size of a parameter for the residual.
func (c *channel) riceBits() int {
	if c.longRice {
		return 5
	}
	return 4
}

// maxRice returns the largest parameter for the residual.
func (c *channel) maxRice() int { return 1<<c.riceBits() - 2 }

// partitions returns the parameter and the residual of each partition.
//
// Parameters:
//   - blockSize: the number of samples in the channel.
func (c *channel) partitions(blockSize int) iter.Seq2[int, []int32] {
	return func(yield func(int, []int32) bool) {
		size, start := blockSize>>c.rice.order, c.order
		for i, k := range c.rice.parameters[:1<<c.rice.order] {
			end := (i + 1) * size
			if !yield(k, c.residual[start:end]) {
				return
			}
			start = end
		}
	}
}

// countBits calculates the exact size of a channel in bits.
//
// Parameters:
//   - c: the channel.
func (e *encoder) countBits(c *channel) uint64 {
	count := uint64(8 + c.zeros)
	switch c.kind {
	case constant:
		return count + uint64(c.size)
	case verbatim:
		return count + uint64(e.blockSize*c.size)
	case filtered:
		count += uint64(4 + 5 + c.order*e.precision)
	}
	count += uint64(c.order*c.size + 2 + 4)
	for k, part := range c.partitions(e.blockSize) {
		count += uint64(c.riceBits() + len(part)*(k+1))
		for _, v := range part {
			count += uint64(bitio.Zigzag(v) >> uint(k))
		}
	}
	return count
}

// encodeChannel selects the coding of a channel, and calculates the residual and its parameters.
//
// Parameters:
//   - c: the channel.
func (e *encoder) encodeChannel(c *channel) {
	if c.size > 32 && allSame(e.side) || c.size <= 32 && allSame(c.samples) {
		c.kind = constant
		return
	}
	switch {
	case e.verbatim || e.blockSize < 5:
		c.kind = verbatim
	case e.kind == lpc.None || e.kind == lpc.Fixed || e.blockSize <= e.maxOrder:
		c.kind = fixed
		if !e.searchFixed(c) {
			c.kind = verbatim
		}
	default:
		c.kind = filtered
		if !e.searchFilter(c) {
			c.kind = verbatim
		}
	}
}

// allSame tells if all samples have the same value.
//
// Parameters:
//   - samples: the samples.
func allSame[T comparable](samples []T) bool {
	for _, v := range samples {
		if v != samples[0] {
			return false
		}
	}
	return true
}

// unknownSize is the size of a channel before the encoder tries a filter.
const unknownSize = math.MaxUint32

// searchFixed finds the best constant filter. The result is false if the residual of all filters is too large.
//
// Parameters:
//   - c: the channel.
func (e *encoder) searchFixed(c *channel) bool {
	sizes := [maxFixedOrder + 1]uint64{unknownSize}
	best, last := 0, min(e.maxOrder, maxFixedOrder)
	for order := e.minOrder; order <= last; order++ {
		if !e.differentiate(c, order, c.size+order >= 32) {
			continue
		}
		if sizes[order] = e.selectRice(c, order); sizes[order] < sizes[best] {
			best = order
		}
	}
	if best == 0 && sizes[0] == unknownSize {
		return false
	}
	if c.order = best; best != last {
		// The C version uses the order after the last one for this comparison.
		e.differentiate(c, best, c.size+last+1 >= 32)
		e.selectRice(c, best)
	}
	return true
}

// differentiate calculates the residual of a constant filter. The result is false if the residual is too large.
//
// Parameters:
//   - c: the channel.
//   - order: the number of coefficients.
//   - check: true if the residual can be too large.
func (e *encoder) differentiate(c *channel, order int, check bool) bool {
	if c.size == 33 {
		return subtractChecked(c.residual, e.side, fixedFilters[order], 0)
	}
	if check {
		return subtractChecked(c.residual, c.samples, fixedFilters[order], 0)
	}
	subtract16.Best(c.residual, c.samples, fixedFilters[order], 0)
	return true
}

// fixedFilters contains the constant filters.
var fixedFilters = [maxFixedOrder + 1][]int32{{}, {1}, {2, -1}, {3, -3, 1}, {4, -6, 4, -1}}

// searchFilter finds the best filter that is specially for the channel. The result is false if its residual is too large.
//
// Parameters:
//   - c: the channel.
func (e *encoder) searchFilter(c *channel) bool {
	if c.size == 33 {
		// The last bit has almost no effect on the filter.
		for i, v := range e.side {
			c.samples[i] = int32(v >> 1)
		}
	}
	order := e.analyzer.Analyze(c.samples, &lpc.Settings{
		Type: e.kind, Search: e.search, Passes: e.passes, MinOrder: e.minOrder, MaxOrder: e.maxOrder,
		Precision: e.precision, MaxShift: maxShift,
	}, &e.filters)

	// try returns the size of the channel for a filter. The parameter is the order minus one.
	try := func(i int) (size uint64, possible bool) {
		if !e.predict(c, e.filters.Values[i][:i+1], e.filters.Shift[i]) {
			return 0, false
		}
		return e.selectRice(c, i+1), true
	}
	switch e.search {
	case lpc.TwoLevel, lpc.FourLevel, lpc.EightLevel:
		order = e.searchLevels(1<<e.search, try)
	case lpc.Full:
		best, smallest := 0, uint64(unknownSize)
		for i := e.minOrder - 1; i < e.maxOrder; i++ {
			if size, possible := try(i); possible && size < smallest {
				best, smallest = i, size
			}
		}
		order = best + 1
	case lpc.Logarithmic:
		order = e.searchLogarithmic(try)
	}
	filter, shift := e.filters.Values[order-1][:order], e.filters.Shift[order-1]
	if e.refine {
		e.refineFilter(c, filter, shift)
	}
	c.order, c.shift = order, shift
	copy(c.filter[:], filter)
	if !e.predict(c, filter, shift) {
		return false
	}
	e.selectRice(c, order)
	return true
}

// searchLevels tries some orders with the same distance and returns the best order.
//
// Parameters:
//   - levels: the number of orders.
//   - try: a function that returns the size of the channel. Its parameter is the order minus one.
func (e *encoder) searchLevels(levels int, try func(int) (uint64, bool)) int {
	best, smallest, last := e.maxOrder-1, uint64(unknownSize), -1
	for level := levels; level > 0; level-- {
		i := e.minOrder + (e.maxOrder-e.minOrder+1)*level/levels - 1
		i = min(max(i, e.minOrder-1), e.maxOrder-1)
		if i == last {
			continue
		}
		last = i
		if size, possible := try(i); possible && size < smallest {
			best, smallest = i, size
		}
	}
	return best + 1
}

// searchLogarithmic looks for the best order in smaller and smaller steps.
//
// Parameters:
//   - try: refer to [encoder.searchLevels].
func (e *encoder) searchLogarithmic(try func(int) (uint64, bool)) int {
	var sizes [lpc.MaxOrder]uint64
	fill(sizes[:], math.MaxUint64)
	best := e.minOrder - 1 + (e.maxOrder-e.minOrder)/3
	for step := 16; step > 0; step >>= 1 {
		last := best
		for i := last - step; i <= last+step; i += step {
			if i < e.minOrder-1 || i >= e.maxOrder || sizes[i] < unknownSize {
				continue
			}
			if size, possible := try(i); possible {
				if sizes[i] = size; size < sizes[best] {
					best = i
				}
			}
		}
	}
	return best + 1
}

// refineFilter tries small changes of the coefficients until the channel does not become smaller.
//
// Parameters:
//   - c: the channel.
//   - filter: the coefficients. The function changes them.
//   - shift: the shift of the filter.
func (e *encoder) refineFilter(c *channel, filter []int32, shift int) {
	limit := int32(1)<<(e.precision-1) - 1
	steps := int32(1)
	for range filter {
		steps *= 3
	}
	smallest := int64(math.MaxInt64)
	for improved := true; improved; {
		improved = false
		for step := int32(0); step < steps; step++ {
			// Each digit of the number in base 3 selects the change of a coefficient.
			var changed [lpc.MaxOrder]int32
			changes, digits := 0, step
			for i, v := range filter {
				difference := (digits+1)%3 - 1
				changed[i] = min(max(v+difference, -limit), limit)
				if digits /= 3; difference != 0 {
					changes++
				}
			}
			if changes > 8 || !e.predict(c, changed[:len(filter)], shift) {
				continue
			}
			if size := int64(e.selectRice(c, len(filter))); size < smallest {
				smallest, improved = size, true
				copy(filter, changed[:])
			}
		}
	}
}

// predict calculates the residual of a filter. The result is false if the residual is too large.
//
// Parameters:
//   - c: the channel.
//   - filter: the coefficients. The first one is for the newest sample.
//   - shift: the number of bits to remove from the sums.
func (e *encoder) predict(c *channel, filter []int32, shift int) bool {
	if c.size > 32 {
		return subtractChecked(c.residual, e.side, filter, shift)
	}
	largest, sample := uint64(0), int64(1)<<(c.size-1)
	for _, v := range filter {
		largest += absolute(sample * int64(v))
	}
	switch {
	case largest>>shift+uint64(sample) > math.MaxInt32:
		return subtractChecked(c.residual, c.samples, filter, shift)
	case c.size+e.precision+bits.Len(uint(len(filter)))-1 <= 32:
		subtract16.Best(c.residual, c.samples, filter, shift)
	default:
		subtract32.Best(c.residual, c.samples, filter, shift)
	}
	return true
}

// selectRice finds the best parameters for the code of the residual. The result is the size of the channel in bits.
//
// Parameters:
//   - c: the channel.
//   - order: the number of coefficients.
func (e *encoder) selectRice(c *channel, order int) uint64 {
	n := e.blockSize
	low, high := maxOrderFor(e.minPartitionOrder, n, order), maxOrderFor(e.maxPartitionOrder, n, order)
	size := uint64(8 + order*c.size + 2 + c.riceBits())
	if c.kind == filtered {
		size += uint64(4 + 5 + order*e.precision)
	}

	rows, most := 1, c.maxRice()
	if e.exactRice {
		rows = most + 1
	}
	if len(c.sums) < rows {
		c.sums = make([][maxPartitions]uint64, rows)
	}
	sums := c.sums[:rows]
	// Calculate the sums of the smallest partitions. The larger partitions use these sums.
	start := order
	for part := range 1 << high {
		end := (part + 1) * (n >> high)
		if e.exactRice {
			unsigned := c.unsigned[start:end]
			for i, v := range c.residual[start:end] {
				unsigned[i] = bitio.Zigzag(v)
			}
			for k := range sums {
				sum := uint64((1 + k) * len(unsigned))
				for _, v := range unsigned {
					sum += uint64(v >> uint(k))
				}
				sums[k][part] = sum
			}
		} else {
			sums[0][part] = sumZigzag.Best(c.residual[start:end])
		}
		start = end
	}

	var code riceCode
	smallest := uint64(unknownSize)
	for code.order = high; ; code.order-- {
		total := e.selectParameters(&code, sums, order, most)
		if total < smallest || low == high {
			c.rice, smallest = code, total
		}
		if code.order == low {
			break
		}
		for k := range sums {
			for i := range 1 << (code.order - 1) {
				sums[k][i] = sums[k][2*i] + sums[k][2*i+1]
			}
		}
	}
	return size + smallest
}

// selectParameters finds the best parameter for each partition. The result is the size of the residual in bits.
//
// Parameters:
//   - code: the order of the partitions. The function writes the parameters.
//   - sums: the sums of the partitions. Refer to channel.
//   - order: the number of samples that have no residual.
//   - most: the largest parameter.
func (e *encoder) selectParameters(code *riceCode, sums [][maxPartitions]uint64, order, most int) uint64 {
	partitions := 1 << code.order
	total := uint64(4 * partitions)
	count := e.blockSize>>code.order - order
	for i := range partitions {
		k := 0
		if e.exactRice {
			for other := range sums {
				if sums[other][i] < sums[k][i] {
					k = other
				}
			}
			total += sums[k][i]
		} else {
			k = bestRice(sums[0][i], count, most)
			total += riceSize(sums[0][i], count, k)
		}
		code.parameters[i] = k
		count = e.blockSize >> code.order
	}
	return total
}

// maxOrderFor limits the number of partitions for a block.
//
// Parameters:
//   - limit: the limit from the options.
//   - n: the number of samples.
//   - order: the number of samples that have no residual.
func maxOrderFor(limit, n, order int) int {
	// All partitions must have the same number of samples.
	limit = min(limit, bits.TrailingZeros(uint(n)))
	if order > 0 {
		limit = min(limit, bits.Len(uint(n/order))-1)
	}
	return limit
}

// riceSize estimates the size of numbers with a Golomb-Rice code, in bits.
//
// Parameters:
//   - sum: the sum of the numbers.
//   - n: the quantity of the numbers.
//   - k: the parameter of the code.
func riceSize(sum uint64, n, k int) uint64 {
	return uint64(n*(k+1)) + (sum-uint64(n>>1))>>uint(k)
}

// bestRice estimates the best parameter for a Golomb-Rice code.
//
// Parameters:
//   - sum: the sum of the numbers.
//   - n: the quantity of the numbers.
//   - most: the largest result.
func bestRice(sum uint64, n, most int) int {
	half := uint64(n >> 1)
	if sum <= half {
		return 0
	}
	mean := min((sum-half)/uint64(n), math.MaxInt32)
	return min(max(bits.Len64(mean)-1, 0), most)
}
