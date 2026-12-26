// Copyright (c) 2003 Michael Niedermayer
// Copyright (c) 2006 Konstantin Shishkov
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

// Ported to Go from libavcodec/jpegls.c, libavcodec/jpegls.h and libavcodec/jpeglsdec.c in FFmpeg 9.1.

// Package jpegls has the method of JPEG-LS (ISO/IEC 14495-1) for the prediction and the codes of samples.
package jpegls

import (
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// Thresholds contains the parameters of a stream. If a number is zero, the usual value applies.
type Thresholds struct {
	Largest    int // The largest value of a sample.
	T1, T2, T3 int // The limits between the groups of gradients.
	Period     int // The number of samples after which old samples become less important.
}

// setUsual replaces the zeros by the usual values.
//
// Parameters:
//   - near: the largest permitted difference between a decoded sample and the correct one.
//   - depth: the number of bits in a sample.
func (t *Thresholds) setUsual(near, depth int) {
	if t.Largest == 0 {
		t.Largest = 1<<uint(depth) - 1
	}
	var usual [3]int
	if t.Largest >= 128 {
		factor := (min(t.Largest, 4095) + 128) >> 8
		usual = [3]int{factor + 2 + 3*near, factor*4 + 3 + 5*near, factor*17 + 4 + 7*near}
	} else {
		factor := 256 / (t.Largest + 1)
		usual = [3]int{max(2, 3/factor+3*near), max(3, 7/factor+5*near), max(4, 21/factor+7*near)}
	}
	lowest := near + 1
	for i, v := range []*int{&t.T1, &t.T2, &t.T3} {
		if *v == 0 {
			if *v = usual[i]; *v > t.Largest || *v < lowest {
				*v = lowest
			}
		}
		lowest = *v
	}
	if t.Period == 0 {
		t.Period = 64
	}
}

// contexts is the number of contexts for samples that are not in a run.
const contexts = 365

// State contains the statistics of the samples.
type State struct {
	Thresholds
	near       int
	step       int // The distance between two values of the differences.
	values     int // The number of different values.
	escapeBits int // The number of bits in a long code.
	limit      int // The largest length of a code.

	sum      [contexts + 2]int // The sum of the sizes of the differences. The last two numbers are for the end of a run.
	bias     [contexts + 2]int
	count    [contexts + 2]int
	offset   [contexts]int // The correction of the prediction.
	runIndex [4]int        // The position in the table of runs, for each component.
}

// runBits gives the number of bits for the size of a run. The size becomes larger after each complete run.
var runBits = [...]uint8{
	0, 0, 0, 0, 1, 1, 1, 1, 2, 2, 2, 2, 3, 3, 3, 3, 4, 4, 5, 5, 6, 6, 7, 7, 8, 9, 10, 11, 12, 13, 14, 15,
	16, 17, 18, 19, 20, 21, 22, 23, 24,
}

// Start sets the parameters of a scan. Call [State.Reset] before the first row.
//
// Parameters:
//   - near: the largest permitted difference between a decoded sample and the correct one.
//   - depth: the number of bits in a sample.
//   - t: the parameters.
func (s *State) Start(near, depth int, t Thresholds) error {
	depth = max(depth, 2)
	t.setUsual(near, depth)
	s.Thresholds, s.near = t, near
	if t.Largest >= 1<<uint(depth) || t.T1 > t.T2 || t.T2 > t.T3 || t.T3 > t.Largest || t.Period > max(255, t.Largest) {
		return picture.Invalid("parameters of JPEG-LS")
	}
	return nil
}

// Reset removes the statistics.
func (s *State) Reset() {
	s.step = s.near*2 + 1
	s.values = (s.Largest+s.step-1)/s.step + 1
	s.escapeBits = bits.Len(uint(s.values - 1))
	depth := max(bits.Len(uint(s.Largest)), 2)
	s.limit = 2*(depth+max(depth, 8)) - s.escapeBits
	for i := range s.sum {
		s.sum[i], s.count[i], s.bias[i] = max((s.values+32)>>6, 2), 1, 0
	}
	s.offset, s.runIndex = [contexts]int{}, [4]int{}
}

// group returns the group of a gradient, from -4 to 4.
//
// Parameters:
//   - v: the gradient.
func (s *State) group(v int) int {
	size := max(v, -v)
	group := 4
	switch {
	case size <= s.near:
		return 0
	case size < s.T1:
		group = 1
	case size < s.T2:
		group = 2
	case size < s.T3:
		group = 3
	}
	if v < 0 {
		return -group
	}
	return group
}

// tooLarge is the result for a code that is not correct.
const tooLarge = -0x10000

// age decreases the importance of old samples in a context.
//
// Parameters:
//   - q: the number of the context.
func (s *State) age(q int) {
	if s.count[q] == s.Period {
		s.sum[q] >>= 1
		s.bias[q] >>= 1
		s.count[q] >>= 1
	}
	s.count[q]++
}

// update adds a difference to the statistics, and returns it with its correct size.
//
// Parameters:
//   - q: the number of the context.
//   - difference: the number in the data.
func (s *State) update(q, difference int) int {
	size := max(difference, -difference)
	if size > 0xFFFF || size > math.MaxInt32-s.sum[q] {
		return tooLarge
	}
	s.sum[q] += size
	difference *= s.step
	s.bias[q] += difference
	s.age(q)
	if bias, count := s.bias[q], s.count[q]; bias <= -count {
		s.bias[q] = max(bias+count, 1-count)
		s.offset[q] = max(s.offset[q]-1, -128)
	} else if bias > 0 {
		s.bias[q] = min(bias-count, 0)
		s.offset[q] = min(s.offset[q]+1, 127)
	}
	return difference
}

// codeSize returns the parameter of the Golomb code that is best for a context.
//
// Parameters:
//   - count, sum: the statistics.
func codeSize(count, sum int) (k int) {
	for uint32(count)<<uint(k) < uint32(sum) {
		k++
	}
	return k
}

// readDifference reads the difference of a sample that is not in a run.
//
// Parameters:
//   - r: the data.
//   - q: the number of the context.
func (s *State) readDifference(r *bitio.Reader, q int) int {
	k := codeSize(s.count[q], s.sum[q])
	v := int(int32(r.Golomb(k, s.limit, s.escapeBits)))
	if v&1 != 0 {
		v = -((v + 1) >> 1)
	} else {
		v >>= 1
	}
	if s.near == 0 && k == 0 && 2*s.bias[q] <= -s.count[q] {
		v = -(v + 1) // The signs are exchanged.
	}
	return s.update(q, v)
}

// readEnd reads the difference of the sample after a run.
//
// Parameters:
//   - r: the data.
//   - kind: 1 if the samples to the left and above are almost the same, or 0.
//   - used: the number of bits in the size of the run.
func (s *State) readEnd(r *bitio.Reader, kind, used int) int {
	q := contexts + kind
	sum := s.sum[q]
	if kind != 0 {
		sum += s.count[q] >> 1
	}
	k := codeSize(s.count[q], sum)
	v := int(int32(r.Golomb(k, s.limit-used-1, s.escapeBits)))
	if v < 0 {
		return tooLarge
	}
	exchanged := 0
	if k == 0 && (kind != 0 || v != 0) && 2*s.bias[q] < s.count[q] {
		exchanged = 1
	}
	if v += kind + exchanged; v&1 != 0 {
		v = exchanged - (v+1)>>1
		s.bias[q]++
	} else {
		v >>= 1
	}
	size := max(v, -v)
	if size > 0xFFFF {
		return tooLarge
	}
	s.sum[q] += size - kind
	s.age(q)
	return v * s.step
}

// errLine shows that a row is not complete.
var errLine = picture.Invalid("row of JPEG-LS")

// DecodeLine reads one row of a component.
//
// Parameters:
//   - s: the statistics.
//   - r: the data.
//   - last: the previous row.
//   - dst: the row.
//   - corner: the first sample of the row before the previous row.
//   - width: the number of samples in a row for all components.
//   - step: the distance between two samples of the component.
//   - component: the number of the component.
func DecodeLine[T uint8 | uint16](s *State, r *bitio.Reader, last, dst []T, corner, width, step, component int) error {
	index := &s.runIndex[component]
	near := s.near
	isNear := func(a, b int) bool { return a-b <= near && b-a <= near }
	left := int(last[0])
	for x := 0; x < width; x += step {
		if r.Left() <= 0 {
			return errLine
		}
		// The samples are: c b d
		//                  a x
		a, b := left, int(last[x])
		c, d := corner, b
		if x+step < width {
			d = int(last[x+step])
		}
		var v int
		if isNear(d, b) && isNear(b, c) && isNear(c, a) {
			// All samples of a run have the same value.
			for r.Flag() {
				size, most := 1<<runBits[*index], (width-x)/step
				for range min(size, most) {
					dst[x] = T(a)
					x += step
				}
				if size > most {
					return nil
				}
				if *index < 31 {
					*index++
				}
				if x >= width {
					return nil
				}
			}
			used := int(runBits[*index])
			for range min(int(r.Bits(used)), (width-x)/step) {
				dst[x] = T(a)
				x += step
			}
			if x >= width {
				return errLine
			}
			b = int(last[x])
			kind := 0
			if isNear(a, b) {
				kind = 1
			}
			difference := s.readEnd(r, kind, used)
			if *index > 0 {
				*index--
			}
			switch {
			case near != 0 && kind != 0:
				v = a + difference
			case b < a:
				v = b - difference
			default:
				v = b + difference
			}
		} else {
			q := s.group(d-b)*81 + s.group(b-c)*9 + s.group(c-a)
			v = max(min(a, b), min(max(a, b), a+b-c)) // The median.
			if q < 0 {
				v = min(max(v-s.offset[-q], 0), s.Largest)
				v -= s.readDifference(r, -q)
			} else {
				v = min(max(v+s.offset[q], 0), s.Largest)
				v += s.readDifference(r, q)
			}
		}
		if near != 0 {
			if v < -near {
				v += s.values * s.step
			} else if v > s.Largest+near {
				v -= s.values * s.step
			}
			v = min(max(v, 0), s.Largest)
		}
		left = int(T(v & s.Largest))
		dst[x] = T(left)
		corner = int(last[x])
	}
	return nil
}
