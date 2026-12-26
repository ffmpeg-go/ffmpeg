// dav1d, prediction from other pictures with vectors
// Copyright © 2018, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// The file COPYING has the licence.

// Ported to Go from src/mc_tmpl.c in dav1d 1.6.0.

//go:build goexperiment.simd

package dav1d

import (
	"simd/archsimd"
	"unsafe"

	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	hasAVX2 := archsimd.X86.AVX2()
	byteKernels.Add("avx2", vectorKernels[uint8](), hasAVX2)
	wordKernels.Add("avx2", vectorKernels[uint16](), hasAVX2)
}

// vectorKernels returns the functions for a CPU with AVX2.
func vectorKernels[P sample]() kernels[P] {
	k := plainKernels[P]()
	k.interpolate, k.prepare = interpolateAVX2[P], prepareAVX2[P]
	k.average, k.combine, k.blend, k.findWeights = averageAVX2[P], combineAVX2[P], blendAVX2[P], findWeightsAVX2[P]
	k.filterAlong, k.findDirection = filterAlongAVX2[P], findDirectionAVX2
	k.wiener, k.findBoxes, k.addBoxes = wienerAVX2[P], findBoxesAVX2[P], addBoxesAVX2[P]
	k.filterRun, k.findIndexes, k.addNoise = filterRunAVX2[P], findIndexesAVX2[P], addNoiseAVX2[P]
	return k
}

// isByte tells if the type of the samples is uint8. The compiler knows the result.
func isByte[P sample]() bool { return unsafe.Sizeof(P(0)) == 1 }

// sameMemory returns a list with a different type for the same samples.
//
// Parameters:
//   - list: the samples. The size of an element must be the same for the two types.
func sameMemory[Q, P sample](list []P) []Q {
	return unsafe.Slice((*Q)(unsafe.Pointer(unsafe.SliceData(list))), len(list))
}

// loadSamples reads 16 samples.
//
// Parameters:
//   - src: the samples.
func loadSamples[P sample](src []P) archsimd.Int16x16 {
	if isByte[P]() {
		return archsimd.LoadUint8x16(sameMemory[uint8](src)).ExtendToUint16().BitsToInt16()
	}
	return archsimd.LoadUint16x16(sameMemory[uint16](src)).BitsToInt16()
}

// storeSamples limits values to the range of a sample and writes them.
//
// Parameters:
//   - dst: the output.
//   - v: the values.
//   - most: the largest value of a sample.
//   - width: the number of samples. If it is larger than 16, the function writes 16 samples.
func storeSamples[P sample](dst []P, v, most archsimd.Int16x16, width int) {
	if isByte[P]() {
		pixels.StoreFewBytes(sameMemory[uint8](dst), pixels.LimitToBytes(v), width)
	} else {
		pixels.StoreWords(sameMemory[uint16](dst), pixels.LimitWords(v, most), width)
	}
}

// storeRows limits a block of values to the range of a sample and writes it.
//
// Parameters:
//   - dst: the output.
//   - stride: the distance between two rows of the output.
//   - src: the values.
//   - from: the distance between two rows of the values.
//   - width, height: the size of the block.
//   - most: the largest value of a sample.
func storeRows[P sample](dst []P, stride int, src []int16, from, width, height int, most int32) {
	limit := archsimd.BroadcastInt16x16(int16(most))
	for y := range height {
		row, in := dst[y*stride:][:width], src[y*from:]
		for x := 0; x < width; x += 16 {
			storeSamples(row[x:], archsimd.LoadInt16x16(in[x:]), limit, width-x)
		}
	}
}

// tapFilter is an interpolation filter without the outer taps that are zero.
type tapFilter struct {
	taps  [8]int16
	first int // The number of zero taps before the filter.
	pairs int // The number of pairs of taps: 2, 3 or 4.
	round int32
	shift uint
}

// newTapFilter makes a filter. The result of the filter is (sum + round) >> shift.
//
// Parameters:
//   - taps: the taps.
//   - round, shift: the numbers for the result.
func newTapFilter(taps *[8]int8, round int32, shift uint) tapFilter {
	f := tapFilter{pairs: 4, round: round, shift: shift}
	switch {
	case taps[0]|taps[7]|taps[1]|taps[6] == 0:
		f.first, f.pairs = 2, 2
	case taps[0]|taps[7] == 0:
		f.first, f.pairs = 1, 3
	}
	for i, v := range taps[f.first : f.first+2*f.pairs] {
		f.taps[i] = int16(v)
	}
	return f
}

// filterBytes applies a filter to samples of 8 bits. The sums have a maximum of 16 bits.
//
// Parameters:
//   - dst: the output. The function writes complete vectors.
//   - stride: the distance between two rows of the output.
//   - src: the samples, from the first one that the filter uses.
//   - from: the distance between two rows of the samples.
//   - step: the distance between two samples for the filter.
//   - width, height: the size of the output.
//   - f: the filter.
func filterBytes(dst []int16, stride int, src []uint8, from, step, width, height int, f *tapFilter) {
	tap := func(i int) archsimd.Int16x16 { return archsimd.BroadcastInt16x16(f.taps[i]) }
	t0, t1, t2, t3, t4, t5, t6, t7 := tap(0), tap(1), tap(2), tap(3), tap(4), tap(5), tap(6), tap(7)
	round, unused := archsimd.BroadcastInt16x16(int16(f.round)), archsimd.BroadcastInt16x16(1<<(16-f.shift))
	for y := range height {
		in, out := src[y*from+f.first*step:], dst[y*stride:]
		for x := 0; x < width; x += 16 {
			at := in[x:]
			sum := round.Add(loadSamples(at).Mul(t0)).Add(loadSamples(at[step:]).Mul(t1))
			sum = sum.Add(loadSamples(at[2*step:]).Mul(t2)).Add(loadSamples(at[3*step:]).Mul(t3))
			if f.pairs > 2 {
				sum = sum.Add(loadSamples(at[4*step:]).Mul(t4)).Add(loadSamples(at[5*step:]).Mul(t5))
				if f.pairs > 3 {
					sum = sum.Add(loadSamples(at[6*step:]).Mul(t6)).Add(loadSamples(at[7*step:]).Mul(t7))
				}
			}
			sum.MulHigh(unused).Store(out[x:])
		}
	}
}

// filterWords applies a filter to values of 16 bits.
//
// Parameters: refer to [filterBytes]. The output can be the same memory as the values.
func filterWords(dst []int16, stride int, src []int16, from, step, width, height int, f *tapFilter) {
	pair := func(i int) archsimd.Int16x16 {
		return archsimd.BroadcastInt32x8(pixels.JoinFactors(f.taps[2*i], f.taps[2*i+1])).AsInt16x16()
	}
	f0, f1, f2, f3 := pair(0), pair(1), pair(2), pair(3)
	round, unused := archsimd.BroadcastInt32x8(f.round), archsimd.BroadcastUint32x8(uint32(f.shift))
	for y := range height {
		in, out := src[y*from+f.first*step:], dst[y*stride:]
		for x := 0; x < width; x += 16 {
			at := in[x:]
			a, b := archsimd.LoadInt16x16(at), archsimd.LoadInt16x16(at[step:])
			low := round.Add(a.InterleaveLoGrouped(b).DotProductPairs(f0))
			high := round.Add(a.InterleaveHiGrouped(b).DotProductPairs(f0))
			a, b = archsimd.LoadInt16x16(at[2*step:]), archsimd.LoadInt16x16(at[3*step:])
			low, high = low.Add(a.InterleaveLoGrouped(b).DotProductPairs(f1)), high.Add(a.InterleaveHiGrouped(b).DotProductPairs(f1))
			if f.pairs > 2 {
				a, b = archsimd.LoadInt16x16(at[4*step:]), archsimd.LoadInt16x16(at[5*step:])
				low, high = low.Add(a.InterleaveLoGrouped(b).DotProductPairs(f2)), high.Add(a.InterleaveHiGrouped(b).DotProductPairs(f2))
				if f.pairs > 3 {
					a, b = archsimd.LoadInt16x16(at[6*step:]), archsimd.LoadInt16x16(at[7*step:])
					low, high = low.Add(a.InterleaveLoGrouped(b).DotProductPairs(f3)), high.Add(a.InterleaveHiGrouped(b).DotProductPairs(f3))
				}
			}
			low.ShiftRight(unused).SaturateToInt16ConcatGrouped(high.ShiftRight(unused)).Store(out[x:])
		}
	}
}

// filterSource applies the first filter to a block.
//
// Parameters:
//   - dst, stride, step, height, f: refer to [filterBytes].
//   - s: the block.
func filterSource[P sample](dst []int16, stride int, s *interpolation[P], step, height int, f *tapFilter) {
	if isByte[P]() {
		filterBytes(dst, stride, sameMemory[uint8](s.src), s.stride, step, s.width, height, f)
	} else {
		filterWords(dst, stride, pixels.Signed(sameMemory[uint16](s.src)), s.stride, step, s.width, height, f)
	}
}

// canRead tells if vector code can read the samples of a block. It reads a maximum of 24 samples after the end of a row.
func (s *interpolation[P]) canRead() bool { return len(s.src) >= (s.height+6)*s.stride+s.width+24 }

// interpolateAVX2 is [interpolate] with vectors.
//
// Parameters: refer to interpolate.
func interpolateAVX2[P sample](dst []P, stride int, s *interpolation[P], rows *middle) {
	if s.across == nil && s.down == nil || !s.canRead() {
		interpolate(dst, stride, s, rows)
		return
	}
	extra := middleBits(s.most)
	switch {
	case s.down == nil:
		f := newTapFilter(s.across, 32+1<<(6-extra)>>1, 6)
		filterSource(rows[:], 128, s, 1, s.height, &f)
	case s.across == nil:
		f := newTapFilter(s.down, 32, 6)
		filterSource(rows[:], 128, s, s.stride, s.height, &f)
	default:
		across, down := newTapFilter(s.across, 1<<(6-extra)>>1, 6-extra), newTapFilter(s.down, 32<<extra, 6+extra)
		filterSource(rows[:], 128, s, 1, s.height+7, &across)
		filterWords(rows[:], 128, rows[:], 128, 128, s.width, s.height, &down)
	}
	storeRows(dst, stride, rows[:], 128, s.width, s.height, s.most)
	archsimd.ClearAVXUpperBits()
}

// prepareAVX2 is [prepare] with vectors.
//
// Parameters: refer to prepare.
func prepareAVX2[P sample](dst []int16, s *interpolation[P], rows *middle) {
	if !s.canRead() || len(dst) < s.width*s.height+16 && s.width < 16 {
		prepare(dst, s, rows)
		return
	}
	extra, bias := middleBits(s.most), middleBias(s.most)
	shift := 6 - extra
	round := int32(1)<<shift>>1 - bias<<shift
	switch {
	case s.across != nil && s.down != nil:
		across, down := newTapFilter(s.across, 1<<shift>>1, shift), newTapFilter(s.down, 32-bias<<6, 6)
		filterSource(rows[:], 128, s, 1, s.height+7, &across)
		filterWords(dst, s.width, rows[:], 128, 128, s.width, s.height, &down)
	case s.across != nil:
		f := newTapFilter(s.across, round, shift)
		filterSource(dst, s.width, s, 1, s.height, &f)
	case s.down != nil:
		f := newTapFilter(s.down, round, shift)
		filterSource(dst, s.width, s, s.stride, s.height, &f)
	default:
		factor, bias := archsimd.BroadcastInt16x16(1<<extra), archsimd.BroadcastInt16x16(int16(bias))
		for y := range s.height {
			in, out := s.src[y*s.stride:], dst[y*s.width:]
			for x := 0; x < s.width; x += 16 {
				loadSamples(in[x:]).Mul(factor).Sub(bias).Store(out[x:])
			}
		}
	}
	archsimd.ClearAVXUpperBits()
}

// mixer calculates the sum of two values with weights.
type mixer struct {
	round archsimd.Int32x8
	shift archsimd.Uint32x8
}

// newMixer prepares the vectors.
//
// Parameters:
//   - round: the number to add to the sum.
//   - shift: the number of low bits that are not necessary.
func newMixer(round int32, shift uint) mixer {
	return mixer{archsimd.BroadcastInt32x8(round), archsimd.BroadcastUint32x8(uint32(shift))}
}

// mix calculates the values.
//
// Parameters:
//   - a, b: the values.
//   - weightA, weightB: the weights.
func (m *mixer) mix(a, b, weightA, weightB archsimd.Int16x16) archsimd.Int16x16 {
	low := a.InterleaveLoGrouped(b).DotProductPairs(weightA.InterleaveLoGrouped(weightB)).Add(m.round)
	high := a.InterleaveHiGrouped(b).DotProductPairs(weightA.InterleaveHiGrouped(weightB)).Add(m.round)
	return low.ShiftRight(m.shift).SaturateToInt16ConcatGrouped(high.ShiftRight(m.shift))
}

// canRead tells if vector code can read the predictions. It reads complete vectors.
func (m *mixture[P]) canRead() bool {
	return min(len(m.first), len(m.second)) >= m.width*(m.height-1)+max(m.width, 16)
}

// averageAVX2 is [average] with vectors.
//
// Parameters: refer to average.
func averageAVX2[P sample](m *mixture[P], weight int32) {
	if !m.canRead() {
		average(m, weight)
		return
	}
	extra := middleBits(m.most)
	mixer := newMixer(8<<extra+middleBias(m.most)*16, extra+4)
	weightA, weightB := archsimd.BroadcastInt16x16(int16(weight)), archsimd.BroadcastInt16x16(int16(16-weight))
	most := archsimd.BroadcastInt16x16(int16(m.most))
	for y := range m.height {
		row, first, second := m.dst[y*m.stride:][:m.width], m.first[y*m.width:], m.second[y*m.width:]
		for x := 0; x < m.width; x += 16 {
			a, b := archsimd.LoadInt16x16(first[x:]), archsimd.LoadInt16x16(second[x:])
			storeSamples(row[x:], mixer.mix(a, b, weightA, weightB), most, m.width-x)
		}
	}
	archsimd.ClearAVXUpperBits()
}

// combineAVX2 is [combine] with vectors.
//
// Parameters: refer to combine.
func combineAVX2[P sample](m *mixture[P], mask []uint8) {
	if !m.canRead() {
		combine(m, mask)
		return
	}
	extra := middleBits(m.most)
	mixer := newMixer(32<<extra+middleBias(m.most)*64, extra+6)
	all, most := archsimd.BroadcastInt16x16(64), archsimd.BroadcastInt16x16(int16(m.most))
	for y := range m.height {
		row, weights := m.dst[y*m.stride:][:m.width], mask[y*m.width:]
		first, second := m.first[y*m.width:], m.second[y*m.width:]
		for x := 0; x < m.width; x += 16 {
			w := pixels.LoadFewBytes(weights[x:], m.width-x).ExtendToUint16().BitsToInt16()
			a, b := archsimd.LoadInt16x16(first[x:]), archsimd.LoadInt16x16(second[x:])
			storeSamples(row[x:], mixer.mix(a, b, w, all.Sub(w)), most, m.width-x)
		}
	}
	archsimd.ClearAVXUpperBits()
}

// findWeightsAVX2 is [findWeights] with vectors.
//
// Parameters: refer to findWeights.
func findWeightsAVX2[P sample](m *mixture[P], weights []uint8) {
	shift := uint(log2(int(m.most)+1)) + middleBits(m.most) - 4
	round, factor := archsimd.BroadcastUint16x16(1<<(shift-5)), archsimd.BroadcastUint16x16(1<<(16-shift))
	least, most := archsimd.BroadcastUint16x16(38), archsimd.BroadcastUint16x16(64)
	// The smallest block has 64 samples.
	for i := 0; i < m.width*m.height; i += 16 {
		difference := archsimd.LoadInt16x16(m.first[i:]).Sub(archsimd.LoadInt16x16(m.second[i:])).Abs().ToBits()
		pixels.ToBytes(difference.Add(round).MulHigh(factor).Add(least).Min(most)).Store(weights[i:])
	}
	archsimd.ClearAVXUpperBits()
}

// blendAVX2 is [blend] with vectors.
//
// Parameters: refer to blend.
func blendAVX2[P sample](dst []P, stride int, src []P, weights []uint8, width, height, sourceStride, stepX, stepY int) {
	if len(dst) < (height-1)*stride+width+16 || len(src) < (height-1)*sourceStride+width+16 {
		blend(dst, stride, src, weights, width, height, sourceStride, stepX, stepY)
		return
	}
	mixer := newMixer(32, 6)
	all, most := archsimd.BroadcastInt16x16(64), archsimd.BroadcastInt16x16(-1).ToBits().ShiftAllRight(1).BitsToInt16()
	for y := range height {
		row, other := dst[y*stride:], src[y*sourceStride:]
		for x := 0; x < width; x += 16 {
			var w archsimd.Int16x16
			if stepX == 0 {
				w = archsimd.BroadcastInt16x16(int16(weights[y*stepY]))
			} else {
				w = pixels.LoadFewBytes(weights[y*stepY+x:], width-x).ExtendToUint16().BitsToInt16()
			}
			storeSamples(row[x:], mixer.mix(loadSamples(row[x:]), loadSamples(other[x:]), all.Sub(w), w), most, width-x)
		}
	}
	archsimd.ClearAVXUpperBits()
}
