// dav1d, prediction from other pictures with vectors
// Copyright © 2018, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// The file COPYING has the licence.

// Ported to Go from src/mc_tmpl.c in dav1d 1.6.0.

//go:build goexperiment.simd && (amd64 || arm64)

package dav1d

import (
	"unsafe"

	"github.com/avsuite-go/ffmpeg/internal/mocomp"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
	"github.com/avsuite-go/ffmpeg/internal/vec"
)

func init() {
	hasAVX2 := vec.HasAVX2()
	byteKernels.Add(vec.NameAVX2, vectorKernels[uint8](), hasAVX2)
	wordKernels.Add(vec.NameAVX2, vectorKernels[uint16](), hasAVX2)
	addAssembly() // This is last, because the assembly code is the fastest.
}

// vectorKernels returns the functions for a CPU with AVX2.
func vectorKernels[P sample]() kernels[P] {
	k := plainKernels[P]()
	k.interpolate, k.prepare = interpolateAVX2[P], prepareAVX2[P]
	k.average, k.combine, k.blend, k.findWeights = averageAVX2[P], combineAVX2[P], blendAVX2[P], findWeightsAVX2[P]
	k.extend, k.filterAlong, k.findDirection = extendAVX2[P], filterAlongAVX2[P], findDirectionAVX2
	k.wiener, k.findBoxes, k.addBoxes = wienerAVX2[P], findBoxesAVX2[P], addBoxesAVX2[P]
	k.filterRun, k.findIndexes, k.addNoise = filterRunAVX2[P], findIndexesAVX2[P], addNoiseAVX2[P]
	k.addTransform = addTransformAVX2[P]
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
func loadSamples[P sample](src []P) vec.Int16x16 {
	if isByte[P]() {
		return vec.LoadUint8x16(sameMemory[uint8](src)).ExtendToUint16().BitsToInt16()
	}
	return vec.LoadUint16x16(sameMemory[uint16](src)).BitsToInt16()
}

// storeSamples limits values to the range of a sample and writes them.
//
// Parameters:
//   - dst: the output.
//   - v: the values.
//   - most: the largest value of a sample.
//   - width: the number of samples. If it is larger than 16, the function writes 16 samples.
func storeSamples[P sample](dst []P, v, most vec.Int16x16, width int) {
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
	limit := vec.BroadcastInt16x16(int16(most))
	for y := range height {
		row, in := dst[y*stride:][:width], src[y*from:]
		for x := 0; x < width; x += 16 {
			storeSamples(row[x:], vec.LoadInt16x16(in[x:]), limit, width-x)
		}
	}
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
func filterBytes(dst []int16, stride int, src []uint8, from, step, width, height int, f *mocomp.Filter) {
	tap := func(i int) vec.Int16x16 { return vec.BroadcastInt16x16(f.Taps[i]) }
	t0, t1, t2, t3, t4, t5, t6, t7 := tap(0), tap(1), tap(2), tap(3), tap(4), tap(5), tap(6), tap(7)
	round, unused := vec.BroadcastInt16x16(int16(f.Round)), vec.BroadcastInt16x16(1<<(16-f.Shift))
	for y := range height {
		in, out := src[y*from+f.First*step:], dst[y*stride:]
		for x := 0; x < width; x += 16 {
			at := in[x:]
			sum := round.Add(loadSamples(at).Mul(t0)).Add(loadSamples(at[step:]).Mul(t1))
			sum = sum.Add(loadSamples(at[2*step:]).Mul(t2)).Add(loadSamples(at[3*step:]).Mul(t3))
			if f.Pairs > 2 {
				sum = sum.Add(loadSamples(at[4*step:]).Mul(t4)).Add(loadSamples(at[5*step:]).Mul(t5))
				if f.Pairs > 3 {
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
func filterWords(dst []int16, stride int, src []int16, from, step, width, height int, f *mocomp.Filter) {
	pair := func(i int) vec.Int16x16 {
		return vec.BroadcastInt32x8(pixels.JoinFactors(f.Taps[2*i], f.Taps[2*i+1])).AsInt16x16()
	}
	f0, f1, f2, f3 := pair(0), pair(1), pair(2), pair(3)
	round, unused := vec.BroadcastInt32x8(f.Round), vec.BroadcastUint32x8(uint32(f.Shift))
	for y := range height {
		in, out := src[y*from+f.First*step:], dst[y*stride:]
		for x := 0; x < width; x += 16 {
			at := in[x:]
			a, b := vec.LoadInt16x16(at), vec.LoadInt16x16(at[step:])
			low := round.Add(a.InterleaveLoGrouped(b).DotProductPairs(f0))
			high := round.Add(a.InterleaveHiGrouped(b).DotProductPairs(f0))
			a, b = vec.LoadInt16x16(at[2*step:]), vec.LoadInt16x16(at[3*step:])
			low, high = low.Add(a.InterleaveLoGrouped(b).DotProductPairs(f1)), high.Add(a.InterleaveHiGrouped(b).DotProductPairs(f1))
			if f.Pairs > 2 {
				a, b = vec.LoadInt16x16(at[4*step:]), vec.LoadInt16x16(at[5*step:])
				low, high = low.Add(a.InterleaveLoGrouped(b).DotProductPairs(f2)), high.Add(a.InterleaveHiGrouped(b).DotProductPairs(f2))
				if f.Pairs > 3 {
					a, b = vec.LoadInt16x16(at[6*step:]), vec.LoadInt16x16(at[7*step:])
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
func filterSource[P sample](dst []int16, stride int, s *interpolation[P], step, height int, f *mocomp.Filter) {
	if isByte[P]() {
		bestFilterBytes(dst, stride, sameMemory[uint8](s.src), s.stride, step, s.width, height, f)
	} else {
		bestFilterWords(dst, stride, pixels.Signed(sameMemory[uint16](s.src)), s.stride, step, s.width, height, f)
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
		f := mocomp.NewFilter(s.across, 32+1<<(6-extra)>>1, 6)
		filterSource(rows[:], 128, s, 1, s.height, &f)
	case s.across == nil:
		f := mocomp.NewFilter(s.down, 32, 6)
		filterSource(rows[:], 128, s, s.stride, s.height, &f)
	default:
		across, down := mocomp.NewFilter(s.across, 1<<(6-extra)>>1, 6-extra), mocomp.NewFilter(s.down, 32<<extra, 6+extra)
		filterSource(rows[:], 128, s, 1, s.height+7, &across)
		bestFilterWords(rows[:], 128, rows[:], 128, 128, s.width, s.height, &down)
	}
	bestStoreRows(dst, stride, rows[:], 128, s.width, s.height, s.most)
	vec.ClearUpperHalves()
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
		across, down := mocomp.NewFilter(s.across, 1<<shift>>1, shift), mocomp.NewFilter(s.down, 32-bias<<6, 6)
		filterSource(rows[:], 128, s, 1, s.height+7, &across)
		bestFilterWords(dst, s.width, rows[:], 128, 128, s.width, s.height, &down)
	case s.across != nil:
		f := mocomp.NewFilter(s.across, round, shift)
		filterSource(dst, s.width, s, 1, s.height, &f)
	case s.down != nil:
		f := mocomp.NewFilter(s.down, round, shift)
		filterSource(dst, s.width, s, s.stride, s.height, &f)
	default:
		factor, bias := vec.BroadcastInt16x16(1<<extra), vec.BroadcastInt16x16(int16(bias))
		for y := range s.height {
			in, out := s.src[y*s.stride:], dst[y*s.width:]
			for x := 0; x < s.width; x += 16 {
				loadSamples(in[x:]).Mul(factor).Sub(bias).Store(out[x:])
			}
		}
	}
	vec.ClearUpperHalves()
}

// mixer calculates the sum of two values with weights.
type mixer struct {
	round vec.Int32x8
	shift vec.Uint32x8
}

// newMixer prepares the vectors.
//
// Parameters:
//   - round: the number to add to the sum.
//   - shift: the number of low bits that are not necessary.
func newMixer(round int32, shift uint) mixer {
	return mixer{vec.BroadcastInt32x8(round), vec.BroadcastUint32x8(uint32(shift))}
}

// mix calculates the values.
//
// Parameters:
//   - a, b: the values.
//   - weightA, weightB: the weights.
func (m *mixer) mix(a, b, weightA, weightB vec.Int16x16) vec.Int16x16 {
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
	if weight == 8 {
		addPredictions(m)
		return
	}
	extra := middleBits(m.most)
	mixer := newMixer(8<<extra+middleBias(m.most)*16, extra+4)
	weightA, weightB := vec.BroadcastInt16x16(int16(weight)), vec.BroadcastInt16x16(int16(16-weight))
	most := vec.BroadcastInt16x16(int16(m.most))
	for y := range m.height {
		row, first, second := m.dst[y*m.stride:][:m.width], m.first[y*m.width:], m.second[y*m.width:]
		for x := 0; x < m.width; x += 16 {
			a, b := vec.LoadInt16x16(first[x:]), vec.LoadInt16x16(second[x:])
			storeSamples(row[x:], mixer.mix(a, b, weightA, weightB), most, m.width-x)
		}
	}
	vec.ClearUpperHalves()
}

// addPredictions is [average] with equal weights. The sums have 16 bits. A sum that is too large gives the largest sample.
//
// Parameters:
//   - m: the predictions.
func addPredictions[P sample](m *mixture[P]) {
	extra := middleBits(m.most)
	round, unused := vec.BroadcastInt16x16(int16(1<<extra+middleBias(m.most)*2)), vec.BroadcastInt16x16(1<<(15-extra))
	most := vec.BroadcastInt16x16(int16(m.most))
	for y := range m.height {
		row, first, second := m.dst[y*m.stride:][:m.width], m.first[y*m.width:], m.second[y*m.width:]
		for x := 0; x < m.width; x += 16 {
			sum := vec.LoadInt16x16(first[x:]).AddSaturated(vec.LoadInt16x16(second[x:])).AddSaturated(round)
			storeSamples(row[x:], sum.MulHigh(unused), most, m.width-x)
		}
	}
	vec.ClearUpperHalves()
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
	all, most := vec.BroadcastInt16x16(64), vec.BroadcastInt16x16(int16(m.most))
	for y := range m.height {
		row, weights := m.dst[y*m.stride:][:m.width], mask[y*m.width:]
		first, second := m.first[y*m.width:], m.second[y*m.width:]
		for x := 0; x < m.width; x += 16 {
			w := pixels.LoadFewBytes(weights[x:], m.width-x).ExtendToUint16().BitsToInt16()
			a, b := vec.LoadInt16x16(first[x:]), vec.LoadInt16x16(second[x:])
			storeSamples(row[x:], mixer.mix(a, b, w, all.Sub(w)), most, m.width-x)
		}
	}
	vec.ClearUpperHalves()
}

// findWeightsAVX2 is [findWeights] with vectors.
//
// Parameters: refer to findWeights.
func findWeightsAVX2[P sample](m *mixture[P], weights []uint8) {
	shift := uint(log2(int(m.most)+1)) + middleBits(m.most) - 4
	round, factor := vec.BroadcastUint16x16(1<<(shift-5)), vec.BroadcastUint16x16(1<<(16-shift))
	least, most := vec.BroadcastUint16x16(38), vec.BroadcastUint16x16(64)
	// The smallest block has 64 samples.
	for i := 0; i < m.width*m.height; i += 16 {
		difference := vec.LoadInt16x16(m.first[i:]).Sub(vec.LoadInt16x16(m.second[i:])).Abs().ToBits()
		pixels.ToBytes(difference.Add(round).MulHigh(factor).Add(least).Min(most)).Store(weights[i:])
	}
	vec.ClearUpperHalves()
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
	all, most := vec.BroadcastInt16x16(64), vec.BroadcastInt16x16(-1).ToBits().ShiftAllRight(1).BitsToInt16()
	for y := range height {
		row, other := dst[y*stride:], src[y*sourceStride:]
		for x := 0; x < width; x += 16 {
			var w vec.Int16x16
			if stepX == 0 {
				w = vec.BroadcastInt16x16(int16(weights[y*stepY]))
			} else {
				w = pixels.LoadFewBytes(weights[y*stepY+x:], width-x).ExtendToUint16().BitsToInt16()
			}
			storeSamples(row[x:], mixer.mix(loadSamples(row[x:]), loadSamples(other[x:]), all.Sub(w), w), most, width-x)
		}
	}
	vec.ClearUpperHalves()
}
