// The transforms of the x264 encoder
// Copyright (C) 2003-2025 x264 project
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from common/dct.c in x264 core 165, commit b35605ac.

package x264

// block4 has the coefficients of a 4x4 block, and block8 has the coefficients of an 8x8 block.
type (
	block4 [16]int32
	block8 [64]int32
)

// butterfly4 is one direction of the forward transform for 4x4 blocks.
//
// Parameters:
//   - a, b, c, d: the inputs.
func butterfly4(a, b, c, d int32) (int32, int32, int32, int32) {
	sumOuter, sumInner, outer, inner := a+d, b+c, a-d, b-c
	return sumOuter + sumInner, 2*outer + inner, sumOuter - sumInner, outer - 2*inner
}

// transform4 calculates the coefficients of the difference between two 4x4 blocks.
//
// Parameters:
//   - dst: gets the coefficients.
//   - source, output: the blocks in the copies of the macroblock.
func transform4[P sample](dst *block4, source, output []P) {
	var t block4
	for i := range 4 {
		s, o := source[i*sourceStride:][:4], output[i*outputStride:][:4]
		t[i], t[4+i], t[8+i], t[12+i] = butterfly4(
			int32(s[0])-int32(o[0]), int32(s[1])-int32(o[1]), int32(s[2])-int32(o[2]), int32(s[3])-int32(o[3]))
	}
	for i := range 4 {
		dst[4*i], dst[4*i+1], dst[4*i+2], dst[4*i+3] = butterfly4(t[4*i], t[4*i+1], t[4*i+2], t[4*i+3])
	}
}

// transformBlocks4 calculates the coefficients of 4 or 16 blocks with 4x4 pixels.
//
// Parameters:
//   - dst: gets the coefficients of all blocks.
//   - source, output: refer to [transform4].
func transformBlocks4[P sample](dst []block4, source, output []P) {
	for i := range dst {
		transform4(&dst[i], source[sourceOffset[i]:], output[outputOffset[i]:])
	}
}

// addInverse4 adds the inverse transform of a 4x4 block to the decoded samples.
//
// Parameters:
//   - output: the samples.
//   - src: the coefficients.
func addInverse4[P sample](output []P, src *block4) {
	butterfly := func(a, b, c, d int32) (int32, int32, int32, int32) {
		sum, difference := a+c, a-c
		odd0, odd1 := b+d>>1, b>>1-d
		return sum + odd0, difference + odd1, difference - odd1, sum - odd0
	}
	var t block4
	for i := range 4 {
		t[4*i], t[4*i+1], t[4*i+2], t[4*i+3] = butterfly(src[i], src[4+i], src[8+i], src[12+i])
	}
	for i := range 4 {
		a, b, c, d := butterfly(t[i], t[4+i], t[8+i], t[12+i])
		output[i] = clipSample[P](int(output[i]) + int(a+32)>>6)
		output[i+outputStride] = clipSample[P](int(output[i+outputStride]) + int(b+32)>>6)
		output[i+2*outputStride] = clipSample[P](int(output[i+2*outputStride]) + int(c+32)>>6)
		output[i+3*outputStride] = clipSample[P](int(output[i+3*outputStride]) + int(d+32)>>6)
	}
}

// addInverseBlocks4 adds the inverse transforms of 4 or 16 blocks with 4x4 pixels.
//
// Parameters:
//   - output: refer to [addInverse4].
//   - src: the coefficients of all blocks.
func addInverseBlocks4[P sample](output []P, src []block4) {
	for i := range src {
		addInverse4(output[outputOffset[i]:], &src[i])
	}
}

// addMean4 adds the same value to all samples of a 4x4 block.
//
// Parameters:
//   - output: the samples.
//   - mean: the coefficient for the mean value.
func addMean4[P sample](output []P, mean int32) {
	v := int(mean+32) >> 6
	for y := range 4 {
		row := output[y*outputStride:][:4]
		for x := range row {
			row[x] = clipSample[P](int(row[x]) + v)
		}
	}
}

// addMeans4 is [addMean4] for 4 or 16 blocks. The coefficients are in order of the rows.
//
// Parameters:
//   - output: the samples.
//   - means: the coefficients.
func addMeans4[P sample](output []P, means []int32) {
	columns := pick(len(means) == 16, 4, 2)
	for i, mean := range means {
		addMean4(output[i/columns*4*outputStride+i%columns*4:], mean)
	}
}

// difference4 returns the sum of the differences between two 4x4 blocks.
//
// Parameters:
//   - source, output: refer to [transform4].
func difference4[P sample](source, output []P) (sum int32) {
	for y := range 4 {
		s, o := source[y*sourceStride:][:4], output[y*outputStride:][:4]
		for x, v := range s {
			sum += int32(v) - int32(o[x])
		}
	}
	return sum
}

// transformMeans8x8 calculates only the coefficients for the mean values of the chroma, for an 8x8 block.
//
// Parameters:
//   - dst: gets the coefficients.
//   - source, output: refer to [transform4].
func transformMeans8x8[P sample](dst *[8]int32, source, output []P) {
	var d [4]int32
	for i := range d {
		d[i] = difference4(source[sourceOffset[i]:], output[outputOffset[i]:])
	}
	dst[0], dst[1], dst[2], dst[3] = means2x2(d[0], d[1], d[2], d[3])
}

// means2x2 is the transform for the mean values of four chroma blocks. It is its own inverse, with a scale.
//
// Parameters:
//   - a, b, c, d: the values in order of the rows.
func means2x2(a, b, c, d int32) (int32, int32, int32, int32) {
	d0, d1, d2, d3 := a+b, c+d, a-b, c-d
	return d0 + d1, d0 - d1, d2 + d3, d2 - d3
}

// transformMeans8x16 is [transformMeans8x8] for a block with 16 rows.
//
// Parameters: refer to transformMeans8x8.
func transformMeans8x16[P sample](dst *[8]int32, source, output []P) {
	var d [8]int32
	for i := range d {
		d[i] = difference4(source[i>>1*4*sourceStride+i&1*4:], output[i>>1*4*outputStride+i&1*4:])
	}
	means2x4(dst, &d)
}

// means2x4 is the transform for the mean values of eight chroma blocks.
//
// Parameters:
//   - dst: gets the coefficients.
//   - d: the values in order of the rows.
func means2x4(dst, d *[8]int32) {
	b0, b1, b2, b3 := d[0]+d[1]+d[2]+d[3], d[4]+d[5]+d[6]+d[7], d[0]-d[1]+d[2]-d[3], d[4]-d[5]+d[6]-d[7]
	b4, b5, b6, b7 := d[0]+d[1]-d[2]-d[3], d[4]+d[5]-d[6]-d[7], d[0]-d[1]-d[2]+d[3], d[4]-d[5]-d[6]+d[7]
	*dst = [8]int32{b0 + b1, b2 + b3, b0 - b1, b2 - b3, b4 - b5, b6 - b7, b4 + b5, b6 + b7}
}

// takeMeans2x4 takes the mean values out of eight chroma blocks and transforms them.
//
// Parameters:
//   - dst: gets the coefficients.
//   - blocks: the blocks in order of the rows.
func takeMeans2x4(dst *[8]int32, blocks []block4) {
	var d [8]int32
	for i := range d {
		d[i], blocks[i][0] = blocks[i][0], 0
	}
	means2x4(dst, &d)
}

// inverseMeans2x4 is the inverse of [means2x4]. The result has no scale.
//
// Parameters:
//   - d: the coefficients.
func inverseMeans2x4(d *[8]int32) [8]int32 {
	b0, b1, b2, b3 := d[0]+d[1]+d[2]+d[3], d[4]+d[5]+d[6]+d[7], d[0]-d[1]+d[2]-d[3], d[4]-d[5]+d[6]-d[7]
	b4, b5, b6, b7 := d[0]+d[1]-d[2]-d[3], d[4]+d[5]-d[6]-d[7], d[0]-d[1]-d[2]+d[3], d[4]-d[5]-d[6]+d[7]
	return [8]int32{b0 + b1, b2 + b3, b0 - b1, b2 - b3, b4 - b5, b6 - b7, b4 + b5, b6 + b7}
}

// hadamardMeans is the transform for the mean values of the luma. The result has no scale.
//
// Parameters:
//   - d: the values. They change to the result.
func hadamardMeans(d *block4) {
	var t block4
	pass := func(dst, src *block4) {
		for i := range 4 {
			a, b, c, e := src[4*i], src[4*i+1], src[4*i+2], src[4*i+3]
			dst[i], dst[4+i], dst[8+i], dst[12+i] = a+b+c+e, a+b-c-e, a-b-c+e, a-b+c-e
		}
	}
	pass(&t, d)
	// The second pass writes the output with rows and columns in the order of the C version.
	for i := range 4 {
		a, b, c, e := t[4*i], t[4*i+1], t[4*i+2], t[4*i+3]
		d[4*i], d[4*i+1], d[4*i+2], d[4*i+3] = a+b+c+e, a+b-c-e, a-b-c+e, a-b+c-e
	}
}

// transformMeans4x4 is the forward transform for the mean values of the luma.
//
// Parameters:
//   - d: the values. They change to the coefficients.
func transformMeans4x4(d *block4) {
	hadamardMeans(d)
	for i := range d {
		d[i] = (d[i] + 1) >> 1
	}
}

// butterfly8 is one direction of the forward transform for 8x8 blocks.
//
// Parameters:
//   - s: the inputs.
func butterfly8(s *[8]int32) [8]int32 {
	s07, s16, s25, s34 := s[0]+s[7], s[1]+s[6], s[2]+s[5], s[3]+s[4]
	a0, a1, a2, a3 := s07+s34, s16+s25, s07-s34, s16-s25
	d07, d16, d25, d34 := s[0]-s[7], s[1]-s[6], s[2]-s[5], s[3]-s[4]
	a4 := d16 + d25 + (d07 + d07>>1)
	a5 := d07 - d34 - (d25 + d25>>1)
	a6 := d07 + d34 - (d16 + d16>>1)
	a7 := d16 - d25 + (d34 + d34>>1)
	return [8]int32{a0 + a1, a4 + a7>>2, a2 + a3>>1, a5 + a6>>2, a0 - a1, a6 - a5>>2, a2>>1 - a3, a4>>2 - a7}
}

// transform8 calculates the coefficients of the difference between two 8x8 blocks.
//
// Parameters:
//   - dst: gets the coefficients.
//   - source, output: refer to [transform4].
func transform8[P sample](dst *block8, source, output []P) {
	var t [8][8]int32
	for y := range t {
		s, o := source[y*sourceStride:][:8], output[y*outputStride:][:8]
		for x, v := range s {
			t[x][y] = int32(v) - int32(o[x])
		}
	}
	for x := range t {
		t[x] = butterfly8(&t[x])
	}
	for i := range 8 {
		row := [8]int32{t[0][i], t[1][i], t[2][i], t[3][i], t[4][i], t[5][i], t[6][i], t[7][i]}
		row = butterfly8(&row)
		for j, v := range row {
			dst[8*j+i] = v
		}
	}
}

// inverseButterfly8 is one direction of the inverse transform for 8x8 blocks.
//
// Parameters:
//   - s: the inputs.
func inverseButterfly8(s *[8]int32) [8]int32 {
	a0, a2, a4, a6 := s[0]+s[4], s[0]-s[4], s[2]>>1-s[6], s[6]>>1+s[2]
	b0, b2, b4, b6 := a0+a6, a2+a4, a2-a4, a0-a6
	a1 := -s[3] + s[5] - s[7] - s[7]>>1
	a3 := s[1] + s[7] - s[3] - s[3]>>1
	a5 := -s[1] + s[7] + s[5] + s[5]>>1
	a7 := s[3] + s[5] + s[1] + s[1]>>1
	b1, b3, b5, b7 := a7>>2+a1, a3+a5>>2, a3>>2-a5, a7-a1>>2
	return [8]int32{b0 + b7, b2 + b5, b4 + b3, b6 + b1, b6 - b1, b4 - b3, b2 - b5, b0 - b7}
}

// addInverse8 adds the inverse transform of an 8x8 block to the decoded samples.
//
// Parameters:
//   - output: the samples.
//   - src: the coefficients.
func addInverse8[P sample](output []P, src *block8) {
	var t [8][8]int32
	for i := range 8 {
		column := [8]int32{src[i], src[8+i], src[16+i], src[24+i], src[32+i], src[40+i], src[48+i], src[56+i]}
		if i == 0 {
			column[0] += 32 // This value rounds the result.
		}
		for j, v := range inverseButterfly8(&column) {
			t[j][i] = v
		}
	}
	for i := range t {
		for j, v := range inverseButterfly8(&t[i]) {
			output[i+j*outputStride] = clipSample[P](int(output[i+j*outputStride]) + int(v>>6))
		}
	}
}

// scanBlock writes the coefficients in the order of the stream.
//
// Parameters:
//   - dst: gets the coefficients.
//   - src: the coefficients of the block.
//   - scan: the position of each coefficient.
func scanBlock(dst, src []int32, scan []uint8) {
	src = src[:len(scan)]
	for i, position := range scan {
		dst[i] = src[position]
	}
}

// subtractBlock writes the difference between two blocks in the order of the stream, and copies the source to the output.
// The encoder uses it when it does not lose information.
//
// Parameters:
//   - dst: gets the differences.
//   - source, output: the blocks in the copies of the macroblock.
//   - scan: the position of each coefficient.
//   - size: the number of columns and rows, 4 or 8.
//
// The function returns the first difference, and tells if one of the other differences is not zero.
func subtractBlock[P sample](dst []int32, source, output []P, scan []uint8, size int) (first int32, nonzero bool) {
	var all int32
	for i, position := range scan {
		// The blocks have the columns of the picture as rows.
		x, y := int(position)/size, int(position)%size
		dst[i] = int32(source[y*sourceStride+x]) - int32(output[y*outputStride+x])
		if i > 0 {
			all |= dst[i]
		}
	}
	copyBlock(output, outputStride, source, sourceStride, size, size)
	return dst[0], all != 0
}

// interleaveCoefficients divides the coefficients of an 8x8 block into four blocks, for the codes with a variable length.
//
// Parameters:
//   - dst: gets the four blocks.
//   - src: the coefficients in the order of the stream.
//   - counts: gets 1 for each block with coefficients. The positions are the positions in the cache.
func interleaveCoefficients(dst []block4, src *block8, counts []uint8) {
	for i := range dst[:4] {
		var all int32
		for j := range 16 {
			v := src[i+4*j]
			all |= v
			dst[i][j] = v
		}
		counts[i&1+i>>1*8] = uint8(toInt(all != 0))
	}
}
