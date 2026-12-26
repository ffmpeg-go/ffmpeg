// dav1d, filter for the edges of the blocks with vectors
// Copyright © 2018, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// The file COPYING has the licence.

// Ported to Go from src/loopfilter_tmpl.c in dav1d 1.6.0.

//go:build goexperiment.simd

package dav1d

import (
	"encoding/binary"
	"math/bits"
	"simd/archsimd"

	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// edgeLanes has the samples near four edges. Each edge has four lanes of a vector.
type edgeLanes struct {
	// The samples across the edges. The first index is the distance to the edge plus 8.
	lines, smoothed [16][16]int16
	// The limits for each edge, four times. The sizes are -1 if the filter of the edge has more than 4 samples or 16 samples.
	edge, inner, high, isLarge, isLargest [4]uint64
	// The number of lanes that are necessary.
	count int
}

// fourTimes returns a number with four copies of a value.
//
// Parameters:
//   - v: the value.
func fourTimes(v int16) uint64 { return uint64(uint16(v)) * 0x0001_0001_0001_0001 }

// lanes makes a vector from the values for each edge.
//
// Parameters:
//   - values: the values.
func lanes(values *[4]uint64) archsimd.Int16x16 {
	return archsimd.LoadUint64x4Array(values).AsInt16x16()
}

// setLimits finds the limits for four edges. It returns the largest class, or -1 if the edges do not have a filter.
//
// Parameters:
//   - l: receives the limits.
//   - r: the edges.
//   - first: the number of the first edge.
func setLimits[P sample](l *edgeLanes, r *edgeRun[P], first int) int {
	all, one, largest := r.masks[0]|r.masks[1]|r.masks[2], int16((r.most+1)>>8), -1
	for k := range l.edge {
		i, level := first+k, uint8(0)
		if all>>uint(i)&1 != 0 {
			level = r.levelAt(i)
		}
		if level == 0 {
			// No difference is smaller than this limit.
			l.edge[k] = fourTimes(-1)
			continue
		}
		limit, class := r.limits[level&63], int(r.masks[1]>>uint(i)&1|r.masks[2]>>uint(i)&1<<1)
		l.edge[k], l.inner[k] = fourTimes(int16(limit.edge)*one), fourTimes(int16(limit.inner)*one)
		l.high[k] = fourTimes(int16(level>>4) * one)
		l.isLarge[k], l.isLargest[k] = fourTimes(-int16(number(class > 0))), fourTimes(-int16(number(class > 1)))
		largest = max(largest, class)
	}
	return largest
}

// filterRunAVX2 is [filterRun] with vectors.
//
// Parameters: refer to filterRun.
func filterRunAVX2[P sample](r *edgeRun[P]) {
	var l edgeLanes
	all := r.masks[0] | r.masks[1] | r.masks[2]
	for i := 0; all>>uint(i) != 0; i += 4 {
		i += bits.TrailingZeros32(all >> uint(i))
		class := setLimits(&l, r, i)
		if class < 0 {
			continue
		}
		l.count = 4 * min(4, bits.Len32(all)-i)
		start := r.start + 4*i*r.along
		// reach is the number of samples that the filter reads on each side.
		size := r.sizes[class]
		reach := min(size/2, 7)
		if r.across == 1 {
			gather(&l, r.pix, start-8, r.along, reach)
		} else {
			for k := 8 - reach; k < 8+reach; k++ {
				loadSamples(r.pix[start+(k-8)*r.across:]).Store(l.lines[k][:])
			}
		}
		changed := l.filter(size, r.most)
		if changed == 0 {
			continue
		}
		if r.across == 1 {
			scatter(&l, r.pix, start-8, r.along, changed)
			continue
		}
		most := archsimd.BroadcastInt16x16(int16(r.most))
		for k := 8 - changed; k < 8+changed; k++ {
			storeSamples(r.pix[start+(k-8)*r.across:], archsimd.LoadInt16x16(l.lines[k][:]), most, l.count)
		}
	}
	archsimd.ClearAVXUpperBits()
}

// loadEight reads 8 samples.
//
// Parameters:
//   - src: the samples.
func loadEight[P sample](src []P) archsimd.Int16x8 {
	if isByte[P]() {
		first := binary.LittleEndian.Uint64(sameMemory[uint8](src))
		return archsimd.Uint64x2{}.SetElem(0, first).AsUint8x16().ExtendLo8ToUint16().BitsToInt16()
	}
	return archsimd.LoadUint16x8(sameMemory[uint16](src)).BitsToInt16()
}

// storeEight writes 8 samples.
//
// Parameters:
//   - dst: the output.
//   - v: the samples.
func storeEight[P sample](dst []P, v archsimd.Int16x8) {
	if isByte[P]() {
		bytes := v.AsUint8x16().PermuteOrZero(archsimd.LoadInt8x16Array(&pixels.LowBytes))
		binary.LittleEndian.PutUint64(sameMemory[uint8](dst), bytes.AsUint64x2().GetElem(0))
	} else {
		v.ToBits().Store(sameMemory[uint16](dst))
	}
}

// flipEight makes the columns of two blocks of 8x8 values the rows. Each half of the vectors has a block.
//
// Parameters:
//   - v: the rows, and then the columns.
func flipEight(v *[8][16]int16) {
	row := func(i int) archsimd.Int16x16 { return archsimd.LoadInt16x16Array(&v[i]) }
	r0, r4 := row(0).InterleaveLoGrouped(row(4)), row(0).InterleaveHiGrouped(row(4))
	r1, r5 := row(1).InterleaveLoGrouped(row(5)), row(1).InterleaveHiGrouped(row(5))
	r2, r6 := row(2).InterleaveLoGrouped(row(6)), row(2).InterleaveHiGrouped(row(6))
	r3, r7 := row(3).InterleaveLoGrouped(row(7)), row(3).InterleaveHiGrouped(row(7))
	r0, r2 = r0.InterleaveLoGrouped(r2), r0.InterleaveHiGrouped(r2)
	r1, r3 = r1.InterleaveLoGrouped(r3), r1.InterleaveHiGrouped(r3)
	r4, r6 = r4.InterleaveLoGrouped(r6), r4.InterleaveHiGrouped(r6)
	r5, r7 = r5.InterleaveLoGrouped(r7), r5.InterleaveHiGrouped(r7)
	r0.InterleaveLoGrouped(r1).StoreArray(&v[0])
	r0.InterleaveHiGrouped(r1).StoreArray(&v[1])
	r2.InterleaveLoGrouped(r3).StoreArray(&v[2])
	r2.InterleaveHiGrouped(r3).StoreArray(&v[3])
	r4.InterleaveLoGrouped(r5).StoreArray(&v[4])
	r4.InterleaveHiGrouped(r5).StoreArray(&v[5])
	r6.InterleaveLoGrouped(r7).StoreArray(&v[6])
	r6.InterleaveHiGrouped(r7).StoreArray(&v[7])
}

// eightLines returns the lines from a position.
//
// Parameters:
//   - first: the index of the first line.
func (l *edgeLanes) eightLines(first int) *[8][16]int16 { return (*[8][16]int16)(l.lines[first:]) }

// columnBlocks returns the first columns of the blocks of 8 columns that are necessary for a vertical edge.
//
// Parameters:
//   - reach: the number of columns on each side of the edge.
func columnBlocks(reach int) []int {
	if reach > 4 {
		return []int{0, 8}
	}
	return []int{4}
}

// gather reads the samples near vertical edges.
//
// Parameters:
//   - l: receives the samples.
//   - src: the samples.
//   - start: the position of the sample that is 8 samples before the first edge.
//   - stride: the distance between two rows.
//   - reach: the number of samples on each side.
func gather[P sample](l *edgeLanes, src []P, start, stride, reach int) {
	for _, x := range columnBlocks(reach) {
		block := l.eightLines(x)
		for i := range block {
			// The function does not read the rows after the edges, because a different goroutine can change them.
			upper, lower := src[start+min(i, l.count-1)*stride+x:], src[start+min(i+8, l.count-1)*stride+x:]
			archsimd.Int16x16{}.SetLo(loadEight(upper)).SetHi(loadEight(lower)).StoreArray(&block[i])
		}
		flipEight(block)
	}
}

// scatter writes the samples near vertical edges.
//
// Parameters:
//   - l: the samples.
//   - dst: the output.
//   - start: the position of the sample that is 8 samples before the first edge.
//   - stride: the distance between two rows.
//   - reach: the number of samples on each side.
func scatter[P sample](l *edgeLanes, dst []P, start, stride, reach int) {
	for _, x := range columnBlocks(reach) {
		block := l.eightLines(x)
		flipEight(block)
		for i := range l.count {
			storeEight(dst[start+i*stride+x:], archsimd.LoadInt16x8(block[i&7][i&8:]))
		}
	}
}

// filter changes the samples near the edges. It returns the number of samples on each side that can be different.
//
// Parameters:
//   - size: the largest number of samples that a filter uses.
//   - most: the largest value of a sample.
func (l *edgeLanes) filter(size int, most int32) int {
	line := func(i int) archsimd.Int16x16 { return archsimd.LoadInt16x16Array(&l.lines[8+i]) }
	// isMore gives -1 for the lanes where the difference of two samples is larger than a limit.
	isMore := func(a, b, limit archsimd.Int16x16) archsimd.Int16x16 {
		return a.Sub(b).Abs().Greater(limit).ToInt16x16()
	}
	one := archsimd.BroadcastInt16x16(int16((most + 1) >> 8))
	inner, high := lanes(&l.inner), lanes(&l.high)
	p1, p0, q0, q1 := line(-2), line(-1), line(0), line(1)

	step, outer := p0.Sub(q0).Abs(), p1.Sub(q1).Abs()
	stop := step.Add(step).Add(outer.ShiftAllRight(1)).Greater(lanes(&l.edge)).ToInt16x16()
	stop = stop.Or(isMore(p1, p0, inner)).Or(isMore(q1, q0, inner))
	var isFlat, isFlatter archsimd.Int16x16
	if size > 4 {
		p2, q2 := line(-3), line(2)
		isLarge := lanes(&l.isLarge)
		isRough := isMore(p2, p1, inner).Or(isMore(q2, q1, inner))
		notFlat := isMore(p2, p0, one).Or(isMore(p1, p0, one)).Or(isMore(q1, q0, one)).Or(isMore(q2, q0, one))
		if size > 6 {
			p3, q3 := line(-4), line(3)
			isRough = isRough.Or(isMore(p3, p2, inner)).Or(isMore(q3, q2, inner))
			notFlat = notFlat.Or(isMore(p3, p0, one)).Or(isMore(q3, q0, one))
		}
		stop = stop.Or(isRough.And(isLarge))
		isFlat = isLarge.AndNot(notFlat.Or(stop))
	}
	isActive := archsimd.BroadcastInt16x16(-1).AndNot(stop)
	if isActive.IsZero() {
		return 0
	}
	if size == 16 && !isFlat.IsZero() {
		notFlat := isMore(line(-7), p0, one).Or(isMore(line(-6), p0, one)).Or(isMore(line(-5), p0, one))
		notFlat = notFlat.Or(isMore(line(4), q0, one)).Or(isMore(line(5), q0, one)).Or(isMore(line(6), q0, one))
		isFlatter = isFlat.And(lanes(&l.isLargest)).AndNot(notFlat)
	}

	isSharp := isActive.AndNot(isFlat)
	l.sharpen(isSharp, isMore(p1, p0, high).Or(isMore(q1, q0, high)), most)
	if isFlat.IsZero() {
		return 2
	}
	if !isFlatter.IsZero() {
		l.smooth(isFlatter, 16)
		if isFlat = isFlat.AndNot(isFlatter); !isFlat.IsZero() {
			l.smooth(isFlat, 8)
		}
		return 6
	}
	size = min(size, 8)
	l.smooth(isFlat, size)
	return size/2 - 1
}

// change replaces a line for some lanes.
//
// Parameters:
//   - i: the distance of the line to the edge.
//   - v: the samples.
//   - mask: -1 for the lanes to change, and 0 for the others.
func (l *edgeLanes) change(i int, v, mask archsimd.Int16x16) {
	line := &l.lines[8+i]
	old := archsimd.LoadInt16x16Array(line)
	old.Xor(old.Xor(v).And(mask)).StoreArray(line)
}

// sharpen applies the filter that keeps the pictures sharp. It changes a maximum of two samples on each side.
//
// Parameters:
//   - mask: -1 for the lanes to change, and 0 for the others.
//   - isHigh: -1 for the lanes with a large variation of the samples, and 0 for the others.
//   - most: the largest value of a sample.
func (l *edgeLanes) sharpen(mask, isHigh archsimd.Int16x16, most int32) {
	if mask.IsZero() {
		return
	}
	line := func(i int) archsimd.Int16x16 { return archsimd.LoadInt16x16Array(&l.lines[8+i]) }
	limit := func(v archsimd.Int16x16) archsimd.Int16x16 {
		return v.Max(archsimd.Int16x16{}).Min(archsimd.BroadcastInt16x16(int16(most)))
	}
	half := int16((most + 1) >> 1)
	smallest, largest := archsimd.BroadcastInt16x16(-half), archsimd.BroadcastInt16x16(half-1)
	p1, p0, q0, q1 := line(-2), line(-1), line(0), line(1)
	step := q0.Sub(p0)
	f := p1.Sub(q1).Max(smallest).Min(largest).And(isHigh).Add(step).Add(step.Add(step)).Max(smallest).Min(largest)
	first := f.Add(archsimd.BroadcastInt16x16(4)).Min(largest).ShiftAllRight(3)
	second := f.Add(archsimd.BroadcastInt16x16(3)).Min(largest).ShiftAllRight(3)
	l.change(-1, limit(p0.Add(second)), mask)
	l.change(0, limit(q0.Sub(first)), mask)
	outer := first.Add(archsimd.BroadcastInt16x16(1)).ShiftAllRight(1).AndNot(isHigh)
	l.change(-2, limit(p1.Add(outer)), mask)
	l.change(1, limit(q1.Sub(outer)), mask)
}

// smooth applies a filter for flat areas. Each result is the mean of the samples in a window. The samples near the middle of the
// window have a weight of 2.
//
// Parameters:
//   - mask: -1 for the lanes to change, and 0 for the others.
//   - size: the number of samples that the filter uses: 6, 8 or 16.
func (l *edgeLanes) smooth(mask archsimd.Int16x16, size int) {
	// The window has last samples on each side. The multiplication by factor is a division by 8 or 16.
	last, factor := size/2-1, uint16(1<<13)
	if size == 16 {
		last, factor = 6, 1<<12
	}
	// line returns the last line for a line that is too far from the edge.
	line := func(i int) archsimd.Int16x16 {
		return archsimd.LoadInt16x16Array(&l.lines[8+max(-last-1, min(i, last))])
	}
	sum := archsimd.BroadcastInt16x16(int16(1 << (15 - bits.TrailingZeros16(factor))))
	for i := -2 * last; i <= 0; i++ {
		sum = sum.Add(line(i))
	}
	scale := archsimd.BroadcastUint16x16(factor)
	for i := -last; i < last; i++ {
		v := sum.Add(line(i))
		if size != 8 {
			v = v.Add(line(i - 1)).Add(line(i + 1))
		}
		v.ToBits().MulHigh(scale).BitsToInt16().StoreArray(&l.smoothed[8+i])
		sum = sum.Add(line(i + last + 1)).Sub(line(i - last))
	}
	for i := -last; i < last; i++ {
		l.change(i, archsimd.LoadInt16x16Array(&l.smoothed[8+i]), mask)
	}
}
