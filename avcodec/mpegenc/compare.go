// Comparison of blocks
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

// Ported to Go from libavcodec/me_cmp.c in FFmpeg 9.1.

package mpegenc

import (
	"math/bits"

	"github.com/ffmpeg-go/ffmpeg/avcodec/blocks"
	"github.com/ffmpeg-go/ffmpeg/internal/kernel"
)

// comparison is a method to compare two blocks. The numbers are the same as in FFmpeg.
type comparison int

// These are the values of [comparison].
const (
	compareSAD       comparison = 0  // The sum of the absolute differences.
	compareSSE       comparison = 1  // The sum of the squared differences.
	compareSATD      comparison = 2  // The sum of the absolute differences after a Hadamard transform.
	compareDCT       comparison = 3  // The sum of the absolute differences after the forward transform.
	comparePSNR      comparison = 4  // The sum of the squared errors of the quantizer.
	compareBits      comparison = 5  // The number of bits for the difference.
	compareRate      comparison = 6  // The rate and the distortion.
	compareZero      comparison = 7  // Always zero.
	compareVSAD      comparison = 8  // The absolute differences between two rows of the difference.
	compareVSSE      comparison = 9  // The squared differences between two rows of the difference.
	compareNSSE      comparison = 10 // The squared differences and the change of the noise.
	compareDCTMax    comparison = 13 // The largest absolute difference after the forward transform.
	compareMedianSAD comparison = 15 // The absolute differences after a prediction with a median.

	compareChroma comparison = 256 // A flag: also compare the chroma.
)

// comparisonNames has the names of the methods for options.
var comparisonNames = map[string]comparison{
	"sad": 0, "sse": 1, "satd": 2, "dct": 3, "psnr": 4, "bit": 5, "rd": 6, "zero": 7, "vsad": 8, "vsse": 9, "nsse": 10,
	"dct264": 14, "dctmax": 13, "chroma": 256, "msad": 15,
}

// method returns the method without the flags.
func (c comparison) method() comparison { return c & 0xFF }

// compareFunc compares two blocks. The result is larger if the difference is larger.
//
// Parameters:
//   - s: the state of the slice. The simple methods do not use it.
//   - a, b: the blocks. The functions for the pixels of one block use only a.
//   - stride: the distance between two rows.
//   - height: the number of rows.
type compareFunc func(s *slice, a, b []byte, stride, height int) int

// compareSet has the functions of one method: for blocks with 16 and 8 columns, and the same for the pixels of one block.
type compareSet struct {
	difference [blocks.Sizes]compareFunc
	single     [blocks.Sizes]compareFunc // They are nil if the method compares only two blocks.
}

// These are the functions that use most of the time.
var (
	sad16       = kernel.New(sad[[16]byte])
	sad8        = kernel.New(sad[[8]byte])
	sse16       = kernel.New(sse[[16]byte])
	sse8        = kernel.New(sse[[8]byte])
	hadamard    = kernel.New(hadamardDifference)
	halfSADs    = newHalfSADs()
	addPixels16 = kernel.New(sumPixels)
	square16    = kernel.New(sumSquares)
)

// comparisons has the functions of each method.
var comparisons map[comparison]compareSet

func init() {
	comparisons = map[comparison]compareSet{
		compareSAD: {difference: [2]compareFunc{
			func(_ *slice, a, b []byte, stride, height int) int { return sad16.Best(a, b, stride, height) },
			func(_ *slice, a, b []byte, stride, height int) int { return sad8.Best(a, b, stride, height) },
		}},
		compareSSE: {difference: [2]compareFunc{
			func(_ *slice, a, b []byte, stride, height int) int { return sse16.Best(a, b, stride, height) },
			func(_ *slice, a, b []byte, stride, height int) int { return sse8.Best(a, b, stride, height) },
		}},
		compareSATD: {
			difference: squares(func(_ *slice, a, b []byte, stride int) int { return hadamard.Best(a, b, stride) }),
			single:     squares(func(_ *slice, a, _ []byte, stride int) int { return hadamardSingle(a, stride) }),
		},
		compareDCT:       {difference: squares((*slice).compareTransform)},
		comparePSNR:      {difference: squares((*slice).compareQuantizer)},
		compareBits:      {difference: squares((*slice).compareBits)},
		compareRate:      {difference: squares((*slice).compareRate)},
		compareDCTMax:    {difference: squares((*slice).compareLargest)},
		compareVSAD:      {difference: rowDifferences(absolute, false), single: rowDifferences(absolute, true)},
		compareVSSE:      {difference: rowDifferences(square, false), single: rowDifferences(square, true)},
		compareNSSE:      {difference: [2]compareFunc{newNoiseSSE(16), newNoiseSSE(8)}},
		compareMedianSAD: {difference: [2]compareFunc{newMedianSAD(16), newMedianSAD(8)}},
		compareZero:      {difference: [2]compareFunc{noDifference, noDifference}, single: [2]compareFunc{noDifference, noDifference}},
	}
}

// noDifference is a comparison that always returns zero.
func noDifference(*slice, []byte, []byte, int, int) int { return 0 }

// absolute returns the absolute value.
func absolute(v int) int { return max(v, -v) }

// square returns the square.
func square(v int) int { return v * v }

// squares makes the functions of a method that compares squares with eight rows.
//
// Parameters:
//   - f: compares two squares. The parameters are the same as for [compareFunc].
func squares(f func(s *slice, a, b []byte, stride int) int) [blocks.Sizes]compareFunc {
	return [blocks.Sizes]compareFunc{
		func(s *slice, a, b []byte, stride, height int) int {
			score := 0
			for y := 0; y < height&^7; y += 8 {
				score += f(s, a[y*stride:], b[min(y*stride, len(b)):], stride)
				score += f(s, a[y*stride+8:], b[min(y*stride+8, len(b)):], stride)
			}
			return score
		},
		func(s *slice, a, b []byte, stride, _ int) int { return f(s, a, b, stride) },
	}
}

// sad adds the absolute differences between two blocks. B has the size of a row.
//
// Parameters: refer to [compareFunc].
func sad[B [16]byte | [8]byte](a, b []byte, stride, height int) int {
	var size B
	sum := int32(0)
	for y := range height {
		p, q := a[y*stride:][:len(size)], b[y*stride:][:len(size)]
		for x := range p {
			d := int32(p[x]) - int32(q[x])
			sign := d >> 31
			sum += (d ^ sign) - sign
		}
	}
	return int(sum)
}

// sse adds the squared differences between two blocks. B has the size of a row.
//
// Parameters: refer to [compareFunc].
func sse[B [16]byte | [8]byte](a, b []byte, stride, height int) int {
	var size B
	sum := int32(0)
	for y := range height {
		p, q := a[y*stride:][:len(size)], b[y*stride:][:len(size)]
		for x := range p {
			d := int32(p[x]) - int32(q[x])
			sum += d * d
		}
	}
	return int(sum)
}

// halfSAD adds the absolute differences between a block and a block that moves by half pixels.
//
// Parameters:
//   - a: the block.
//   - b: the pixels for the block that moves.
//   - stride: the distance between two rows.
//   - height: the number of rows.
type halfSAD func(a, b []byte, stride, height int) int

// newHalfSADs makes the table of the functions for each block size and position. Refer to [blocks.HalfPels].
func newHalfSADs() (table [blocks.Sizes][4]*kernel.Table[halfSAD]) {
	for size, width := range []int{16, 8} {
		for position := range 4 {
			table[size][position] = kernel.New(newHalfSAD(width, position))
		}
	}
	return table
}

// newHalfSAD makes the plain version of a function. It rounds up.
//
// Parameters:
//   - width: the number of columns.
//   - position: refer to [blocks.HalfPels].
func newHalfSAD(width, position int) halfSAD {
	right, down := position&1, position>>1
	return func(a, b []byte, stride, height int) int {
		sum := int32(0)
		for y := range height {
			p, q, r := a[y*stride:][:width], b[y*stride:][:width+right], b[(y+down)*stride:][:width+right]
			for x := range p {
				// If the block does not move in a direction, two of the values are the same, and the result is also correct.
				v := (int32(q[x]) + int32(q[x+right]) + int32(r[x]) + int32(r[x+right]) + 2) >> 2
				if position != 3 {
					v = (int32(q[x]) + int32(r[x+right]) + 1) >> 1
				}
				d := int32(p[x]) - v
				sign := d >> 31
				sum += (d ^ sign) - sign
			}
		}
		return int(sum)
	}
}

// newMedianSAD makes the function that adds the errors of a prediction from the left, upper and upper left values of the
// difference.
//
// Parameters:
//   - width: the number of columns.
func newMedianSAD(width int) compareFunc {
	return func(_ *slice, a, b []byte, stride, height int) int {
		at := func(x, y int) int { return int(a[y*stride+x]) - int(b[y*stride+x]) }
		sum := absolute(at(0, 0))
		for x := 1; x < width; x++ {
			sum += absolute(at(x, 0) - at(x-1, 0))
		}
		for y := 1; y < height; y++ {
			sum += absolute(at(0, y) - at(0, y-1))
			for x := 1; x < width; x++ {
				up, left := at(x, y-1), at(x-1, y)
				sum += absolute(at(x, y) - median(up, left, up+left-at(x-1, y-1)))
			}
		}
		return sum
	}
}

// median returns the middle one of three values.
func median[T int | int16](a, b, c T) T { return max(min(a, b), min(max(a, b), c)) }

// newNoiseSSE makes the function that adds the squared differences and the change of the noise.
//
// Parameters:
//   - width: the number of columns.
func newNoiseSSE(width int) compareFunc {
	return func(s *slice, a, b []byte, stride, height int) int {
		difference, noise := 0, 0
		for y := range height {
			p, q := a[y*stride:], b[y*stride:]
			for x := range width {
				difference += square(int(p[x]) - int(q[x]))
			}
			if y+1 == height {
				break
			}
			for x := range width - 1 {
				noise += absolute(int(p[x])-int(p[x+stride])-int(p[x+1])+int(p[x+stride+1])) -
					absolute(int(q[x])-int(q[x+stride])-int(q[x+1])+int(q[x+stride+1]))
			}
		}
		weight := 8
		if s != nil {
			weight = s.options.noiseWeight
		}
		return difference + absolute(noise)*weight
	}
}

// rowDifferences makes the functions that compare each row with the next row.
//
// Parameters:
//   - f: changes a difference before the sum.
//   - single: true to compare the rows of the first block, and false to compare the rows of the difference.
func rowDifferences(f func(int) int, single bool) (functions [blocks.Sizes]compareFunc) {
	for i, width := range []int{16, 8} {
		functions[i] = func(_ *slice, a, b []byte, stride, height int) int {
			sum := 0
			for y := range height - 1 {
				for x := y * stride; x < y*stride+width; x++ {
					d := int(a[x]) - int(a[x+stride])
					if !single {
						d -= int(b[x]) - int(b[x+stride])
					}
					sum += f(d)
				}
			}
			return sum
		}
	}
	return functions
}

// hadamardDifference adds the absolute coefficients of the difference between two squares.
//
// Parameters:
//   - a, b: the squares.
//   - stride: the distance between two rows.
func hadamardDifference(a, b []byte, stride int) int {
	var v [64]int32
	for y := range 8 {
		row, p, q := v[y*8:][:8], a[y*stride:][:8], b[y*stride:][:8]
		for x := range row {
			row[x] = int32(q[x]) - int32(p[x])
		}
	}
	sum, _ := sumHadamard(&v)
	return sum
}

// hadamardSingle adds the absolute coefficients of a square, but not the mean value.
//
// Parameters:
//   - a: the square.
//   - stride: the distance between two rows.
func hadamardSingle(a []byte, stride int) int {
	var v [64]int32
	for y := range 8 {
		row, p := v[y*8:][:8], a[y*stride:][:8]
		for x := range row {
			row[x] = int32(p[x])
		}
	}
	sum, mean := sumHadamard(&v)
	return sum - absolute(mean)
}

// sumHadamard does a Hadamard transform.
//
// Parameters:
//   - v: the values. The function changes them.
//
// It returns the sum of the absolute coefficients, and the first coefficient.
func sumHadamard(v *[64]int32) (sum, first int) {
	for y := range 8 {
		butterflies(v[y*8:][:8], 1)
	}
	total := int32(0)
	for x := range 8 {
		butterflies(v[x:], 8)
		for y := range 8 {
			total += max(v[y*8+x], -v[y*8+x])
		}
	}
	return int(total), int(v[0])
}

// butterflies does a Hadamard transform for one row or column. The order of the results is not important.
//
// Parameters:
//   - v: the values.
//   - step: the distance between two values.
func butterflies(v []int32, step int) {
	_ = v[7*step]
	a0, a1 := v[0]+v[step], v[0]-v[step]
	a2, a3 := v[2*step]+v[3*step], v[2*step]-v[3*step]
	a4, a5 := v[4*step]+v[5*step], v[4*step]-v[5*step]
	a6, a7 := v[6*step]+v[7*step], v[6*step]-v[7*step]
	b0, b2, b1, b3 := a0+a2, a0-a2, a1+a3, a1-a3
	b4, b6, b5, b7 := a4+a6, a4-a6, a5+a7, a5-a7
	v[0], v[4*step], v[step], v[5*step] = b0+b4, b0-b4, b1+b5, b1-b5
	v[2*step], v[6*step], v[3*step], v[7*step] = b2+b6, b2-b6, b3+b7, b3-b7
}

// sumPixels adds the pixels of a macroblock.
//
// Parameters:
//   - src: the pixels.
//   - stride: the distance between two rows.
func sumPixels(src []byte, stride int) int {
	sum := uint32(0)
	for y := range 16 {
		for _, v := range src[y*stride:][:16] {
			sum += uint32(v)
		}
	}
	return int(sum)
}

// sumSquares adds the squares of the pixels of a macroblock. The parameters are the same as for [sumPixels].
func sumSquares(src []byte, stride int) int {
	sum := uint32(0)
	for y := range 16 {
		for _, v := range src[y*stride:][:16] {
			sum += uint32(v) * uint32(v)
		}
	}
	return int(sum)
}

// transformDifference transforms the difference between two squares.
//
// Parameters:
//   - a, b: the squares.
//   - stride: the distance between two rows.
func transformDifference(a, b []byte, stride int) (d block) {
	blocks.Subtract.Best(&d, a, b, stride)
	blocks.Forward.Best(&d)
	return d
}

// compareTransform adds the absolute coefficients of the difference between two squares.
//
// Parameters: refer to [transformDifference].
func (s *slice) compareTransform(a, b []byte, stride int) (sum int) {
	d := transformDifference(a, b, stride)
	return sumAbsolute(&d)
}

// sumAbsolute adds the absolute values in a block.
//
// Parameters:
//   - b: the block.
func sumAbsolute(b *block) (sum int) {
	for _, v := range b {
		sum += absolute(int(v))
	}
	return sum
}

// compareLargest finds the largest absolute coefficient of the difference between two squares.
//
// Parameters: refer to [transformDifference].
func (s *slice) compareLargest(a, b []byte, stride int) (largest int) {
	d := transformDifference(a, b, stride)
	for _, v := range d {
		largest = max(largest, absolute(int(v)))
	}
	return largest
}

// compareQuantizer adds the squared errors of the quantizer for the difference between two squares.
//
// Parameters: refer to [transformDifference].
func (s *slice) compareQuantizer(a, b []byte, stride int) (sum int) {
	s.intra = false
	var d block
	blocks.Subtract.Best(&d, a, b, stride)
	exact := d
	last, _ := s.quantize(s, &d, 0, s.qscale)
	s.lastIndex[0] = last
	s.unquantize.inter(s, &d, 0, s.qscale)
	blocks.Inverse.Best(&d)
	for i, v := range d {
		sum += square(int(v) - int(exact[i]))
	}
	return sum
}

// compareRate calculates the rate and the distortion of the difference between two squares.
//
// Parameters: refer to [transformDifference].
func (s *slice) compareRate(a, b []byte, stride int) int {
	var d block
	bits := s.countBits(&d, a, b, stride)
	if s.lastIndex[0] >= 0 {
		if s.intra {
			s.unquantize.intra(s, &d, 0, s.qscale)
		} else {
			s.unquantize.inter(s, &d, 0, s.qscale)
		}
	}
	blocks.Inverse.Best(&d)
	var result, original [64]byte
	for y := range 8 {
		copy(result[y*8:][:8], b[y*stride:])
		copy(original[y*8:][:8], a[y*stride:])
	}
	blocks.Add.Best(result[:], 8, &d)
	return sse8.Best(result[:], original[:], 8, 8) + (bits*s.qscale*s.qscale*109+64)>>7
}

// compareBits counts the bits for the difference between two squares.
//
// Parameters: refer to [transformDifference].
func (s *slice) compareBits(a, b []byte, stride int) int {
	var d block
	return s.countBits(&d, a, b, stride)
}

// countBits quantizes the difference between two squares and counts the bits of the codes.
//
// Parameters:
//   - d: gets the coefficients.
//   - a, b, stride: refer to [transformDifference].
func (s *slice) countBits(d *block, a, b []byte, stride int) (count int) {
	blocks.Subtract.Best(d, a, b, stride)
	last, _ := s.quantize(s, d, 0, s.qscale)
	s.lastIndex[0] = last
	first, lengths := 0, &s.lengths.inter
	if s.intra {
		first, lengths = 1, &s.lengths.intra
		count = int(s.lengths.lumaDC[int(d[0])+256])
	}
	if last < first {
		return count
	}
	run := 0
	for i := first; i < last; i++ {
		if level := int(d[s.scan.order[i]]); level == 0 {
			run++
		} else {
			count += lengths.bits(lengths.normal, run, level, s.lengths.escape)
			run = 0
		}
	}
	return count + lengths.bits(lengths.last, run, int(d[s.scan.order[last]]), s.lengths.escape)
}

// squareRoot returns the square root without the fraction. It is ff_sqrt in FFmpeg.
//
// Parameters:
//   - v: the number. It must not be negative.
func squareRoot(v uint32) int {
	if v == 0 {
		return 0
	}
	root := uint32(1) << ((bits.Len32(v) + 1) / 2)
	for {
		next := (root + v/root) / 2
		if next >= root {
			return int(root)
		}
		root = next
	}
}
