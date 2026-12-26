// LAME, selection of the Huffman tables
// Copyright (c) 1999-2005 Takehiro Tominaga
// Copyright (c) 2002-2005 Gabriel Bouvigne
// Copyright (c) 1999 Albert L Faber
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

// Ported to Go from libmp3lame/takehiro.c and libmp3lame/tables.c in LAME 3.100.

package lame

import (
	"math/bits"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec/mpegaudio"
)

// pairCode is a Huffman table for pairs of values.
type pairCode struct {
	codes   [256]uint32
	lengths [256]uint8 // The lengths do not include the signs.
	extra   int        // The number of bits for the part of a value above 15.
}

// pairCodes contains the Huffman tables by the number in the stream.
var pairCodes = func() *[32]pairCode {
	t := new([32]pairCode)
	for i := range t {
		codes, extra := mpegaudio.PairCodes(i)
		t[i].extra = extra
		for _, c := range codes {
			t[i].codes[c.Symbol], t[i].lengths[c.Symbol] = c.Bits, uint8(c.Length)
		}
	}
	return t
}()

// quadCode is a Huffman table for groups of four values that are 0, 1 or -1.
type quadCode struct {
	codes   [16]uint32
	lengths [16]uint8 // The lengths do not include the signs.
}

// quadCodes contains the two tables for groups of four values.
var quadCodes = func() (t [2]quadCode) {
	for i := range t {
		for _, c := range mpegaudio.QuadCodes(i) {
			t[i].codes[c.Symbol], t[i].lengths[c.Symbol] = c.Bits, uint8(c.Length)
		}
	}
	return t
}()

// quadSums contains the numbers of bits for a group of four values with their signs. The low half is for the first table, and
// the high half is for the second table.
var quadSums = func() (t [16]uint32) {
	for i := range t {
		signs := i&1 + i>>1&1 + i>>2&1 + i>>3
		t[i] = uint32(int(quadCodes[0].lengths[i])+signs) | uint32(int(quadCodes[1].lengths[i])+signs)<<16
	}
	return t
}()

// candidates contains the Huffman tables that can be the best ones for a region.
type candidates struct {
	tables [3]int

	// lengths contains the numbers of bits for a pair of values, for all three tables. Each number has [sumBits] bits. The index
	// is the first value multiplied by 16, plus the second value. Values larger than 15 use the index of 15.
	lengths [256]uint64
}

const (
	sumBits   = 21  // This is sufficient for the sum of the lengths of 288 pairs.
	noTable   = 255 // The length for a table that does not exist. All other lengths are smaller.
	smallPair = 15  // The largest value without additional bits.
)

// newCandidates makes a list of tables. If two tables need the same number of bits, the first one has priority.
//
// Parameters:
//   - tables: the numbers of the tables in the stream.
func newCandidates(tables ...int) *candidates {
	c := new(candidates)
	copy(c.tables[:], tables)
	for x := range 16 {
		for y := range 16 {
			for i := range c.tables {
				length := noTable
				if i < len(tables) {
					code := &pairCodes[tables[i]]
					length = int(code.lengths[x<<4|y]) + btoi(x > 0) + btoi(y > 0)
					length += (btoi(x == smallPair) + btoi(y == smallPair)) * code.extra
				}
				c.lengths[x<<4|y] |= uint64(length) << (i * sumBits)
			}
		}
	}
	return c
}

var (
	// smallCandidates contains the tables for a region by its largest value, if this value is not more than 15.
	smallCandidates = func() (t [smallPair + 1]*candidates) {
		for v := 1; v <= smallPair; v++ {
			switch {
			case v == 1:
				t[v] = newCandidates(1)
			case v == 2:
				t[v] = newCandidates(2, 3)
			case v == 3:
				t[v] = newCandidates(5, 6)
			case v <= 5:
				t[v] = newCandidates(7, 8, 9)
			case v <= 7:
				t[v] = newCandidates(10, 11, 12)
			default:
				t[v] = newCandidates(13, 16, 15)
			}
		}
		return t
	}()

	// largeCandidates contains the tables for larger values. The index is the number of bits of the largest value minus 15.
	largeCandidates = func() (t [14]*candidates) {
		for i := 1; i < len(t); i++ {
			first, second := 16, 24
			for pairCodes[first].extra < i {
				first++
			}
			for pairCodes[second].extra < i {
				second++
			}
			t[i] = newCandidates(first, second)
		}
		return t
	}()
)

// chooseTable selects the best Huffman table for a region, and returns its number and the number of bits. It is choose_table in
// LAME.
//
// Parameters:
//   - values: the values of the region. The number of values must be even.
func chooseTable(values []int32) (table, size int) {
	largest := largestOf.Best(values)
	switch {
	case largest == 0:
		return 0, 0
	case largest <= smallPair:
		return smallCandidates[largest].choose(values)
	case largest > largestValue:
		return 0, tooManyBits
	}
	return largeCandidates[bits.Len32(uint32(largest-smallPair))].choose(values)
}

// choose returns the number of the best table and the number of bits.
//
// Parameters:
//   - values: refer to chooseTable.
func (c *candidates) choose(values []int32) (table, size int) {
	sum := uint64(0)
	for ; len(values) >= 2; values = values[2:] {
		sum += c.lengths[min(uint32(values[0]), smallPair)<<4|min(uint32(values[1]), smallPair)]
	}
	const mask = 1<<sumBits - 1
	table, size = c.tables[0], int(sum&mask)
	for _, t := range c.tables[1:] {
		sum >>= sumBits
		if n := int(sum & mask); n < size {
			table, size = t, n
		}
	}
	return table, size
}

// divisions contains the numbers of bands in the first two regions, minus 1. The index is the number of bands with pairs.
var divisions = [longBands + 1][2]uint8{
	{0, 0}, {0, 0}, {0, 0}, {0, 0}, {0, 0}, {0, 1}, {1, 1}, {1, 1}, {1, 2}, {2, 2}, {2, 3}, {2, 3},
	{3, 4}, {3, 4}, {3, 4}, {4, 5}, {4, 5}, {4, 6}, {5, 6}, {5, 6}, {5, 7}, {6, 7}, {6, 7},
}

// newDivisions selects the regions for each number of pairs. It is huffman_init in LAME.
//
// Parameters:
//   - edges: the first line of each band.
func newDivisions(edges *[longBands + 1]int) *[granuleSize/2 + 1][2]uint8 {
	t := new([granuleSize/2 + 1][2]uint8)
	for i := 1; i < len(t); i++ {
		bands := 1
		for edges[bands] < 2*i {
			bands++
		}
		// fit decreases a number of bands until the end is not after the pairs.
		fit := func(count uint8, start int) uint8 {
			for v := int(count); v >= 0; v-- {
				if edges[start+v+1] <= 2*i {
					return uint8(v)
				}
			}
			return count
		}
		t[i][0] = fit(divisions[bands][0], 0)
		t[i][1] = fit(divisions[bands][1], int(t[i][0])+1)
	}
	return t
}

// regions tells how the values of a granule are divided between the Huffman tables.
type regions struct {
	bits      int // The number of bits of the values.
	pairs     int // The end of the pairs of values.
	ones      int // The end of the groups of four values.
	onesBits  int // The number of bits of these groups.
	onesTable int
	tables    [3]int
	counts    [2]int // The number of bands in the first two regions, minus 1.
}

// countOnes selects the table for the groups of four values that are not larger than 1. The groups go from the field ones to the
// field pairs.
//
// Parameters:
//   - sums: the numbers of bits for the two tables. Refer to quadSums.
func (r *regions) countOnes(sums uint32) {
	first, second := int(sums&0xffff), int(sums>>16)
	r.onesBits, r.onesTable = min(first, second), btoi(first > second)
}

// quadIndex returns the index of a group of four values in a quadCode.
//
// Parameters:
//   - v: the values, which are 0 or 1.
func quadIndex(v []int32) int32 { return v[0]<<3 | v[1]<<2 | v[2]<<1 | v[3] }

// countValues selects the regions and the Huffman tables, and returns the number of bits. It is noquant_count_bits in LAME.
//
// Parameters:
//   - g: the granule.
//   - history: the function writes the number of bands with pairs here. It can be nil.
func (q *quantizer) countValues(g *granule, history *noiseHistory) int {
	i := min(granuleSize, (g.last+2)&^1)
	if history != nil {
		history.pairs = 0
	}
	for i > 1 && g.values[i-1]|g.values[i-2] == 0 {
		i -= 2
	}
	g.regions.ones = i
	sums := uint32(0)
	for ; i > 3; i -= 4 {
		v := g.values[i-4:][:4]
		if uint32(v[0]|v[1]|v[2]|v[3]) > 1 {
			break
		}
		sums += quadSums[quadIndex(v)]
	}
	g.countOnes(sums)
	size := g.onesBits
	g.pairs = i
	if i == 0 {
		return size
	}

	var end [2]int // The ends of the first two regions.
	switch g.blockType {
	case blockShort:
		end = [2]int{3 * q.short[3], i}
	case blockNormal:
		d := q.divisions[i/2]
		g.counts = [2]int{int(d[0]), int(d[1])}
		end = [2]int{q.long[d[0]+1], q.long[d[0]+d[1]+2]}
	default:
		g.counts = [2]int{7, longBands - 1 - 7 - 1}
		end = [2]int{q.long[7+1], i}
	}
	start := 0
	for j, stop := range [3]int{end[0], end[1], i} {
		if stop = min(stop, i); start < stop {
			var n int
			g.tables[j], n = chooseTable(g.values[start:stop])
			size += n
			start = stop
		}
	}
	if history != nil && g.blockType == blockNormal {
		for q.long[history.pairs] < g.pairs {
			history.pairs++
		}
	}
	return size
}

// countBits quantizes a granule and returns the number of bits. It is count_bits in LAME.
//
// Parameters:
//   - g: the granule.
//   - roots: the values v^(3/4) of the granule, multiplied by the factors of the bands.
//   - history: the last quantization, or nil.
func (q *quantizer) countBits(g *granule, roots *[granuleSize]float32, history *noiseHistory) int {
	factor := inverseSteps[g.gain]
	if g.largest > largestValue/factor {
		return tooManyBits
	}
	g.quantize(roots, factor, history)
	if q.substep {
		smallest := float32(0.634521682242439 / float64(inverseSteps[g.gain+g.coarse]))
		at := 0
		for i := range g.scaleCount {
			width := g.widths[i]
			if q.half[i] {
				clearSmall.Best(g.values[at:][:width], roots[at:], smallest)
			}
			at += width
		}
	}
	return q.countValues(g, history)
}

// quantize calculates the values. It is quantize_xrpow in LAME.
//
// Parameters:
//   - roots: refer to countBits.
//   - factor: the inverse of the step.
//   - history: the last quantization, or nil. The function does not calculate the values of a band if the step is the same.
func (g *granule) quantize(roots *[granuleSize]float32, factor float32, history *noiseHistory) {
	// These functions quantize a number of bands in one operation.
	const (
		same = iota
		normal
		small
	)
	functions := [...]func([]int32, []float32, float32){func([]int32, []float32, float32) {}, quantizeRoots.Best, quantizeSmallRoots.Best}

	kind, start, at := same, 0, 0
	unchanged := history != nil && g.gain == history.gain
	bands := longBands
	if g.blockType == blockShort {
		bands = maxBands
	}
	for i, last := 0, false; i < bands && !last; i++ {
		step, end := -1, at+g.widths[i]
		if unchanged || g.blockType == blockNormal {
			step = g.step(i)
		}
		next := normal
		switch {
		case unchanged && history.steps[i] == step:
			next = same
		case end > g.last:
			// All values after the last line are zero. If this line has not changed, it is also zero now, as in LAME.
			last, end = true, max(g.last+1, at)
			clear(g.values[g.last:])
		case history != nil && history.pairs > 0 && i >= history.pairs && history.steps[i] > 0 && step >= history.steps[i]:
			next = small // The values were not larger than 1, and the step is not smaller now.
		}
		if next != kind {
			functions[kind](g.values[start:at], roots[start:at], factor)
			kind, start = next, at
		}
		at = end
	}
	functions[kind](g.values[start:at], roots[start:at], factor)
}

// divideRegions looks for better regions. It is best_huffman_divide in LAME.
//
// Parameters:
//   - g: the granule.
func (q *quantizer) divideRegions(g *granule) {
	if g.blockType == blockShort && q.granules == 1 {
		return
	}
	original := g.regions
	var pairs regionPairs
	if g.blockType == blockNormal {
		pairs.find(g, &q.long)
		pairs.addThird(g, &original, &q.long)
	}
	i := original.pairs
	if i == 0 || uint32(g.values[i-2]|g.values[i-1]) > 1 || g.ones+2 > granuleSize {
		return
	}

	// Move the first pair with small values to the groups of four values.
	moved := g.regions
	moved.ones = g.ones + 2
	sums := uint32(0)
	for i = moved.ones; i > moved.pairs; i -= 4 {
		sums += quadSums[quadIndex(g.values[i-4:i])]
	}
	moved.pairs = i
	moved.countOnes(sums)
	if g.blockType == blockNormal {
		pairs.addThird(g, &moved, &q.long)
		return
	}
	moved.bits = moved.onesBits
	middle := min(q.long[7+1], i)
	for j, v := range [2][]int32{g.values[:middle], g.values[middle:i]} {
		if len(v) > 0 {
			var n int
			moved.tables[j], n = chooseTable(v)
			moved.bits += n
		}
	}
	if moved.bits < g.bits {
		g.regions = moved
	}
}

// regionPairs contains the best first two regions for each end of the second region.
type regionPairs [7 + 15 + 1]struct {
	bits, first int
	tables      [2]int
}

// find calculates the best regions. It is recalc_divide_init in LAME.
//
// Parameters:
//   - g: the granule.
//   - edges: the first line of each band.
func (p *regionPairs) find(g *granule, edges *[longBands + 1]int) {
	for i := range p {
		p[i].bits = tooManyBits
	}
	for i := 0; i < 16 && edges[i+1] < g.pairs; i++ {
		middle := edges[i+1]
		table, size := chooseTable(g.values[:middle])
		for j := 0; j < 8 && edges[i+j+2] < g.pairs; j++ {
			second, n := chooseTable(g.values[middle:edges[i+j+2]])
			if best := &p[i+j]; best.bits > size+n {
				best.bits, best.first, best.tables = size+n, i, [2]int{table, second}
			}
		}
	}
}

// addThird calculates the third region, and changes the regions of a granule if the result is better. It is recalc_divide_sub in
// LAME.
//
// Parameters:
//   - g: the granule.
//   - r: the ends of the pairs and of the groups of four values.
//   - edges: refer to find.
func (p *regionPairs) addThird(g *granule, r *regions, edges *[longBands + 1]int) {
	for i := 2; i <= longBands && edges[i] < r.pairs; i++ {
		first := &p[i-2]
		size := first.bits + r.onesBits
		if g.bits <= size {
			break
		}
		table, n := chooseTable(g.values[edges[i]:r.pairs])
		if size += n; g.bits <= size {
			continue
		}
		g.regions = *r
		g.bits = size
		g.counts = [2]int{first.first, i - 2 - first.first}
		g.tables = [3]int{first.tables[0], first.tables[1], table}
	}
}

// scaleLimits contains the numbers of values that the scale factors can have, for each number of the sizes in MPEG-1.
var scaleLimits = func() (t [16][2]int) {
	for i := range t {
		for j := range t[i] {
			t[i][j] = 1 << mpegaudio.ScaleSizes[j][i]
		}
	}
	return t
}()

// scaleGroups contains the first scale factors of the groups that the second granule can copy from the first one.
var scaleGroups = [5]int{0, 6, 11, 16, 21}

// These are special values of a scale factor.
const (
	scaleCopied = -1 // The second granule uses the scale factor of the first one.
	scaleFree   = -2 // The scale factor has no effect, because all values are zero.
)

// shareScales looks for scale factors of the second granule that are the same as in the first one. It is scfsi_calc in LAME.
//
// Parameters:
//   - first, second: the granules of one channel.
//   - shared: the function writes the groups that the second granule does not contain here.
func shareScales(first, second *granule, shared *[4]bool) {
	for i := range shared {
		start, end := scaleGroups[i], scaleGroups[i+1]
		shared[i] = true
		for j := start; j < end; j++ {
			if first.scales[j] != second.scales[j] && second.scales[j] >= 0 {
				shared[i] = false
			}
		}
		if shared[i] {
			for j := start; j < end; j++ {
				second.scales[j] = scaleCopied
			}
		}
	}
	var largest, count [2]int
	for i, v := range second.scales[:longBands-1] {
		if part := btoi(i >= 11); v != scaleCopied {
			count[part]++
			largest[part] = max(largest[part], v)
		}
	}
	for i, limits := range scaleLimits {
		if largest[0] < limits[0] && largest[1] < limits[1] {
			size := int(mpegaudio.ScaleSizes[0][i])*count[0] + int(mpegaudio.ScaleSizes[1][i])*count[1]
			if second.scaleBits > size {
				second.scaleBits, second.compression = size, i
			}
		}
	}
}

// storeScales looks for the smallest coding of the scale factors. It is best_scalefac_store in LAME.
//
// Parameters:
//   - index: the number of the granule in the frame.
//   - channel: the number of the channel.
func (q *quantizer) storeScales(index, channel int) {
	g, scales := &q.parts[index][channel], q.parts[index][channel].scales[:]
	scales = scales[:g.scaleCount]
	changed := false
	at := 0
	for i := range scales {
		if largestOf.Best(g.values[at:][:g.widths[i]]) == 0 {
			scales[i] = scaleFree
			changed = true
		}
		at += g.widths[i]
	}

	if g.coarse == 0 && !g.emphasis {
		all := 0
		for _, v := range scales {
			all |= max(v, 0)
		}
		if all&1 == 0 && all != 0 {
			for i, v := range scales {
				if v > 0 {
					scales[i] = v >> 1
				}
			}
			g.coarse, changed = 1, true
		}
	}

	if !g.emphasis && g.blockType != blockShort && q.granules == 2 {
		possible := true
		for i := 11; i < longBands-1; i++ {
			possible = possible && (scales[i] >= int(mpegaudio.Emphasis[i]) || scales[i] == scaleFree)
		}
		if possible {
			for i := 11; i < longBands-1; i++ {
				if scales[i] > 0 {
					scales[i] -= int(mpegaudio.Emphasis[i])
				}
			}
			g.emphasis, changed = true, true
		}
	}

	shared := &q.shared[channel]
	*shared = [4]bool{}
	if index == 1 && q.parts[0][channel].blockType != blockShort && g.blockType != blockShort {
		shareScales(&q.parts[0][channel], g, shared)
		changed = false
	}
	for i, v := range scales {
		if v == scaleFree {
			scales[i] = 0
		}
	}
	if changed {
		q.countScales(g)
	}
}

// countScales selects the sizes of the scale factors. The result is false if a scale factor is too large. It is scale_bitcount in
// LAME.
//
// Parameters:
//   - g: the granule.
func (q *quantizer) countScales(g *granule) bool {
	if q.granules == 2 {
		return g.countScales()
	}
	return g.countLowScales()
}

// countScales is the version of [quantizer.countScales] for MPEG-1.
func (g *granule) countScales() bool {
	scales := g.scales[:g.scaleCount]
	counts := [2]int{18, 18}
	if g.blockType != blockShort {
		counts = [2]int{11, 10}
		if !g.emphasis {
			possible := true
			for i := 11; i < longBands-1; i++ {
				possible = possible && scales[i] >= int(mpegaudio.Emphasis[i])
			}
			if possible {
				g.emphasis = true
				for i := 11; i < longBands-1; i++ {
					scales[i] -= int(mpegaudio.Emphasis[i])
				}
			}
		}
	}
	first, second := max(0, slices.Max(scales[:g.firstScales])), max(0, slices.Max(scales[g.firstScales:]))
	g.scaleBits = tooManyBits
	for i, limits := range scaleLimits {
		size := int(mpegaudio.ScaleSizes[0][i])*counts[0] + int(mpegaudio.ScaleSizes[1][i])*counts[1]
		if first < limits[0] && second < limits[1] && g.scaleBits > size {
			g.scaleBits, g.compression = size, i
		}
	}
	return g.scaleBits != tooManyBits
}

// lowScaleLimits contains the largest scale factors for low sample rates, without and with an emphasis.
var lowScaleLimits = [2][4]int{{15, 15, 7, 7}, {7, 3, 0, 0}}

// countLowScales is the version of [quantizer.countScales] for low sample rates.
func (g *granule) countLowScales() bool {
	table := btoi(g.emphasis)
	partition := &mpegaudio.LowRateFactors[2*table][btoi(g.blockType == blockShort)]
	var sizes [4]int
	at, total := 0, 0
	for i, count := range partition {
		largest := 0
		for _, v := range g.scales[at:][:count] {
			largest = max(largest, v)
		}
		if largest > lowScaleLimits[table][i] {
			return false
		}
		sizes[i] = bits.Len(uint(largest))
		total += sizes[i] * int(count)
		at += int(count)
	}
	g.partition, g.sizes, g.scaleBits = partition, sizes, total
	if g.emphasis {
		g.compression = 500 + sizes[0]*3 + sizes[1]
	} else {
		g.compression = (sizes[0]*5+sizes[1])<<4 + sizes[2]<<2 + sizes[3]
	}
	return true
}
