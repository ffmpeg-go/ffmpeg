// The quantization of the x264 encoder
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

// Ported to Go from common/quant.c in x264 core 165, commit b35605ac.

package x264

// quantizeOne quantizes a coefficient.
//
// Parameters:
//   - v: the coefficient.
//   - factor: the factor, with 16 bits for the fraction.
//   - bias: the value to add before the multiplication.
func quantizeOne(v int32, factor, bias uint32) int32 {
	sign := v >> 31
	level := int32((bias + uint32((v^sign)-sign)) * factor >> 16)
	return (level ^ sign) - sign
}

// quantize quantizes all coefficients of a block. It tells if a coefficient is not zero.
//
// Parameters:
//   - d: the coefficients. They change to the levels.
//   - factors, bias: the values for each coefficient. Refer to [quantizeOne].
func quantize(d []int32, factors, bias []uint32) bool {
	factors, bias = factors[:len(d)], bias[:len(d)]
	var all int32
	for i, v := range d {
		v = quantizeOne(v, factors[i], bias[i])
		d[i] = v
		all |= v
	}
	return all != 0
}

// quantizeBlocks quantizes four 4x4 blocks. It returns a bit for each block with levels.
//
// Parameters:
//   - d: the blocks.
//   - factors, bias: refer to [quantize].
func quantizeBlocks(d []block4, factors, bias *[16]uint32) (mask uint) {
	for i := range d[:4] {
		if quantize(d[i][:], factors[:], bias[:]) {
			mask |= 1 << i
		}
	}
	return mask
}

// quantizeMeans quantizes the coefficients for mean values. It tells if a coefficient is not zero.
//
// Parameters:
//   - d: the coefficients. They change to the levels.
//   - factor, bias: refer to [quantizeOne].
func quantizeMeans(d []int32, factor, bias uint32) bool {
	var all int32
	for i, v := range d {
		v = quantizeOne(v, factor, bias)
		d[i] = v
		all |= v
	}
	return all != 0
}

// dequantize converts levels to coefficients.
//
// Parameters:
//   - d: the levels. They change to the coefficients.
//   - factors: the factor for each level.
//   - shift: the number of bits to shift to the left. It is negative for a shift to the right.
func dequantize(d, factors []int32, shift int) {
	factors = factors[:len(d)]
	if shift >= 0 {
		for i := range d {
			d[i] = d[i] * factors[i] << shift
		}
		return
	}
	round := int32(1) << (-shift - 1)
	for i := range d {
		d[i] = (d[i]*factors[i] + round) >> -shift
	}
}

// dequantize4 converts the levels of a 4x4 block.
//
// Parameters:
//   - d: refer to [dequantize].
//   - factors: the factors for each remainder of the quantizer.
//   - quantizer: the quantizer.
func dequantize4(d *block4, factors *[6][16]int32, quantizer int) {
	dequantize(d[:], factors[quantizer%6][:], quantizer/6-4)
}

// dequantize8 converts the levels of an 8x8 block.
//
// Parameters: refer to [dequantize4].
func dequantize8(d *block8, factors *[6][64]int32, quantizer int) {
	dequantize(d[:], factors[quantizer%6][:], quantizer/6-6)
}

// dequantizeMeans converts the levels for the mean values of the luma.
//
// Parameters: refer to [dequantize4].
func dequantizeMeans(d *block4, factors *[6][16]int32, quantizer int) {
	factor, shift := factors[quantizer%6][0], quantizer/6-6
	if shift >= 0 {
		for i := range d {
			d[i] *= factor << shift
		}
		return
	}
	round := int32(1) << (-shift - 1)
	for i := range d {
		d[i] = (d[i]*factor + round) >> -shift
	}
}

// inverseChromaMeans2x4 converts the levels for the mean values of eight chroma blocks, and does the inverse transform.
//
// Parameters:
//   - d: the levels.
//   - factors, quantizer: refer to [dequantize4].
func inverseChromaMeans2x4(d *[8]int32, factors *[6][16]int32, quantizer int) [8]int32 {
	factor := factors[quantizer%6][0] << (quantizer / 6)
	out := inverseMeans2x4(d)
	for i := range out {
		out[i] = (out[i]*factor + 32) >> 6
	}
	return out
}

// roundedChromaMeans returns the change of the samples for the mean values of the chroma, with 6 bits for the fraction.
//
// Parameters:
//   - d: the levels, 4 or 8.
//   - factor: the factor for the levels.
func roundedChromaMeans(d []int32, factor int32) (out [8]int32) {
	if len(d) == 8 {
		out = inverseMeans2x4((*[8]int32)(d))
		for i := range out {
			out[i] = (out[i]*factor + 2080) >> 6 // The value rounds two times.
		}
		return out
	}
	out[0], out[1], out[2], out[3] = means2x2(d[0], d[1], d[2], d[3])
	for i := range 4 {
		out[i] = out[i]*factor>>5 + 32
	}
	return out
}

// reduceChromaMeans makes the levels for the mean values of the chroma smaller while the decoded samples stay the same.
// It tells if a level is not zero.
//
// Parameters:
//   - d: the levels, 4 or 8.
//   - factor: the factor for the levels.
func reduceChromaMeans(d []int32, factor int32) (nonzero bool) {
	original := roundedChromaMeans(d, factor)
	var all int32
	for _, v := range original[:len(d)] {
		all |= v
	}
	if all>>6 == 0 {
		return false // The levels do not change the samples.
	}
	for i := len(d) - 1; i >= 0; i-- {
		level := d[i]
		sign := level>>31 | 1
		for level != 0 {
			d[i] = level - sign
			var changed int32
			for j, v := range roundedChromaMeans(d, factor) {
				changed |= v ^ original[j]
			}
			if changed>>6 != 0 {
				nonzero = true
				d[i] = level
				break
			}
			level -= sign
		}
	}
	return nonzero
}

// denoise makes the coefficients smaller and adds them to the statistics for the noise.
//
// Parameters:
//   - d: the coefficients.
//   - sums: the sums of the absolute coefficients.
//   - offsets: the value to subtract from each coefficient.
func denoise(d []int32, sums, offsets []uint32) {
	sums, offsets = sums[:len(d)], offsets[:len(d)]
	for i, v := range d {
		sign := v >> 31
		v = (v ^ sign) - sign
		sums[i] += uint32(v)
		v = max(v-int32(offsets[i]), 0)
		d[i] = (v ^ sign) - sign
	}
}

// decimateScore returns a small number if the levels of a block are not important. The encoder then removes them.
//
// Parameters:
//   - d: the levels in the order of the stream, 15, 16 or 64.
func decimateScore(d []int32) int {
	table := decimateTable4[:]
	if len(d) == 64 {
		table = decimateTable8[:]
	}
	score, i := 0, lastNonzero(d)
	for i >= 0 {
		if uint32(d[i]+1) > 2 {
			return 9
		}
		i--
		run := 0
		for i >= 0 && d[i] == 0 {
			i--
			run++
		}
		score += int(table[run])
	}
	return score
}

// lastNonzero returns the index of the last level that is not zero, or -1.
//
// Parameters:
//   - d: the levels.
func lastNonzero(d []int32) int {
	i := len(d) - 1
	for i >= 0 && d[i] == 0 {
		i--
	}
	return i
}

// runLevels has the levels of a block without the zeros.
type runLevels struct {
	last   int       // The index of the last level.
	mask   uint32    // It has a bit for each level that is not zero.
	levels [18]int32 // The levels from the last to the first.
}

// find finds the levels of a block. The block must have a minimum of one level. The function returns the number of levels.
//
// Parameters:
//   - d: the levels of the block in the order of the stream.
func (r *runLevels) find(d []int32) (count int) {
	r.last, r.mask = lastNonzero(d), 0
	for i := r.last; i >= 0; i-- {
		if d[i] != 0 {
			r.levels[count] = d[i]
			r.mask |= 1 << i
			count++
		}
	}
	return count
}
