// Copyright (C) 2016 foo86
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

// Ported to Go from libavcodec/dcadct.c in FFmpeg 9.1.

package dca

// The transforms in this file use integers with 24 bits. The tables contain 23 bits after the point.

// evenCosines contains the cosines for a transform with 8 values.
var evenCosines = [8][8]int32{
	{8348215, 8027397, 7398092, 6484482, 5321677, 3954362, 2435084, 822227},
	{8027397, 5321677, 822227, -3954362, -7398092, -8348215, -6484482, -2435084},
	{7398092, 822227, -6484482, -8027397, -2435084, 5321677, 8348215, 3954362},
	{6484482, -3954362, -8027397, 822227, 8348215, 2435084, -7398092, -5321677},
	{5321677, -7398092, -2435084, 8348215, -822227, -8027397, 3954362, 6484482},
	{3954362, -8348215, 5321677, 2435084, -8027397, 6484482, 822227, -7398092},
	{2435084, -6484482, 8348215, -7398092, 3954362, 822227, -5321677, 8027397},
	{822227, -2435084, 3954362, -5321677, 6484482, -7398092, 8027397, -8348215},
}

// oddCosines contains the cosines for a transform with 8 values in which the first value has no factor.
var oddCosines = [8][7]int32{
	{8227423, 7750063, 6974873, 5931642, 4660461, 3210181, 1636536},
	{6974873, 3210181, -1636536, -5931642, -8227423, -7750063, -4660461},
	{4660461, -3210181, -8227423, -5931642, 1636536, 7750063, 6974873},
	{1636536, -7750063, -4660461, 5931642, 6974873, -3210181, -8227423},
	{-1636536, -7750063, 4660461, 5931642, -6974873, -3210181, 8227423},
	{-4660461, -3210181, 8227423, -5931642, -1636536, 7750063, -6974873},
	{-6974873, 3210181, 1636536, -5931642, 8227423, -7750063, 4660461},
	{-8227423, 7750063, -6974873, 5931642, -4660461, 3210181, -1636536},
}

// sumFactors16 contains the factors for two blocks with 8 values.
var sumFactors16 = [16]int32{
	4199362, 4240198, 4323885, 4454708, 4639772, 4890013, 5221943, 5660703, -6245623, -7040975, -8158494, -9809974,
	-12450076, -17261920, -28585092, -85479984,
}

// sumFactors32 contains the factors for two blocks with 16 values.
var sumFactors32 = [32]int32{
	4195568, 4205700, 4226086, 4256977, 4298755, 4351949, 4417251, 4495537, 4587901, 4695690, 4820557, 4964534, 5130115,
	5320382, 5539164, 5791261, -6082752, -6421430, -6817439, -7284203, -7839855, -8509474, -9328732, -10350140,
	-11654242, -13371208, -15725922, -19143224, -24533560, -34264200, -57015280, -170908480,
}

// lastFactors32 contains the factors for the last step of a transform with 32 values.
var lastFactors32 = [32]int32{
	1048892, 1051425, 1056522, 1064244, 1074689, 1087987, 1104313, 1123884, 1146975, 1173922, 1205139, 1241133, 1282529,
	1330095, 1384791, 1447815, -1520688, -1605358, -1704360, -1821051, -1959964, -2127368, -2332183, -2587535, -2913561,
	-3342802, -3931480, -4785806, -6133390, -8566050, -14253820, -42727120,
}

// lastFactors64 contains the factors for the last step of a transform with 64 values.
var lastFactors64 = [64]int32{
	741511, 741958, 742853, 744199, 746001, 748262, 750992, 754197, 757888, 762077, 766777, 772003, 777772, 784105,
	791021, 798546, 806707, 815532, 825054, 835311, 846342, 858193, 870912, 884554, 899181, 914860, 931667, 949686,
	969011, 989747, 1012012, 1035941, -1061684, -1089412, -1119320, -1151629, -1186595, -1224511, -1265719, -1310613,
	-1359657, -1413400, -1472490, -1537703, -1609974, -1690442, -1780506, -1881904, -1996824, -2128058, -2279225,
	-2455101, -2662128, -2909200, -3208956, -3579983, -4050785, -4667404, -5509372, -6726913, -8641940, -12091426,
	-20144284, -60420720,
}

// oddFactors16 contains the factors of the second block with 8 values.
var oddFactors16 = [8]int32{
	4214598, 4383036, 4755871, 5425934, 6611520, 8897610, 14448934, 42791536,
}

// oddFactors32 contains the factors of the second block with 16 values.
var oddFactors32 = [16]int32{
	4199362, 4240198, 4323885, 4454708, 4639772, 4890013, 5221943, 5660703, 6245623, 7040975, 8158494, 9809974,
	12450076, 17261920, 28585092, 85479984,
}

// sumPairs adds each value with an even index to the next value.
//
// Parameters:
//   - dst: the output.
//   - src: the input, with the double length.
func sumPairs(dst, src []int32) {
	for i := range dst {
		dst[i] = src[2*i] + src[2*i+1]
	}
}

// sumLastPairs adds each value with an even index to the value before it. The parameters are those of sumPairs.
func sumLastPairs(dst, src []int32) {
	dst[0] = src[0]
	for i := 1; i < len(dst); i++ {
		dst[i] = src[2*i] + src[2*i-1]
	}
}

// takeEven copies the values with an even index. The parameters are those of sumPairs.
func takeEven(dst, src []int32) {
	for i := range dst {
		dst[i] = src[2*i]
	}
}

// sumOdd adds each value with an odd index to the one before it. The parameters are those of sumPairs.
func sumOdd(dst, src []int32) {
	dst[0] = src[1]
	for i := 1; i < len(dst); i++ {
		dst[i] = src[2*i-1] + src[2*i+1]
	}
}

// transformEven calculates a transform with evenCosines.
//
// Parameters:
//   - dst: the output.
//   - src: the input.
func transformEven(dst, src *[8]int32) {
	for i := range dst {
		sum := int64(0)
		for j, v := range src {
			sum += int64(evenCosines[i][j]) * int64(v)
		}
		dst[i] = round(sum, 23)
	}
}

// transformOdd calculates a transform with oddCosines. The parameters are those of transformEven.
func transformOdd(dst, src *[8]int32) {
	for i := range dst {
		sum := int64(src[0]) << 23
		for j, v := range src[1:] {
			sum += int64(oddCosines[i][j]) * int64(v)
		}
		dst[i] = round(sum, 23)
	}
}

// joinEven makes one block from two blocks. The factors are for the output.
//
// Parameters:
//   - dst: the output.
//   - src: the two blocks.
//   - factors: the factors for the output.
func joinEven(dst, src, factors []int32) {
	n := len(dst) / 2
	first, second := src[:n], src[n:2*n]
	for i, a := range first {
		b := second[i]
		dst[i] = multiply(factors[i], a+b, 23)
		dst[2*n-1-i] = multiply(factors[2*n-1-i], a-b, 23)
	}
}

// joinOdd makes one block from two blocks. The factors are for the second block.
//
// Parameters: refer to joinEven.
func joinOdd(dst, src, factors []int32) {
	n := len(dst) / 2
	first, second := src[:n], src[n:2*n]
	for i, a := range first {
		b := multiply(factors[i], second[i], 23)
		dst[i], dst[2*n-1-i] = a+b, a-b
	}
}

// limitAll limits values to 24 bits.
//
// Parameters:
//   - values: the values.
func limitAll(values []int32) {
	for i, v := range values {
		values[i] = limit(v)
	}
}

// reduce copies the input of a transform, and removes two bits if the values are large.
//
// Parameters:
//   - dst: the output.
//   - src: the input.
//
// The result is the number of bits that the function removed.
func reduce(dst, src []int32) uint {
	sum := int32(0)
	for _, v := range src {
		sum += max(v, -v)
	}
	shift := uint(0)
	if sum > 0x400000 {
		shift = 2
	}
	for i, v := range src {
		dst[i] = (v + 1<<shift>>1) >> shift
	}
	return shift
}

// finishTransform makes the output of a transform from the last block.
//
// Parameters:
//   - dst: the output.
//   - src: the block. The function changes it.
//   - shift: the result of reduce.
func finishTransform(dst, src []int32, shift uint) {
	for i, v := range src {
		src[i] = limit(v << shift)
	}
	n := len(dst) / 2
	for i := range n {
		a, b := src[i], src[2*n-1-i]
		dst[i], dst[n+i] = limit(a-b), limit(a+b)
	}
}

// block returns 8 values of a slice.
//
// Parameters:
//   - values: the slice.
//   - i: the number of the block.
func block(values []int32, i int) *[8]int32 { return (*[8]int32)(values[8*i:]) }

// transform32 calculates the first half of an inverse MDCT.
//
// Parameters:
//   - dst: the output.
//   - src: the coefficients.
func transform32(dst, src *[32]int32) {
	var a, b [32]int32
	shift := reduce(a[:], src[:])

	sumPairs(b[:16], a[:])
	sumLastPairs(b[16:], a[:])
	limitAll(b[:])

	sumPairs(a[:8], b[:16])
	sumLastPairs(a[8:16], b[:16])
	takeEven(a[16:24], b[16:])
	sumOdd(a[24:], b[16:])
	limitAll(a[:])

	transformEven(block(b[:], 0), block(a[:], 0))
	for i := 1; i < 4; i++ {
		transformOdd(block(b[:], i), block(a[:], i))
	}
	limitAll(b[:])

	joinEven(a[:16], b[:16], sumFactors16[:])
	joinOdd(a[16:], b[16:], oddFactors16[:])
	limitAll(a[:])

	joinEven(b[:], a[:], lastFactors32[:])
	finishTransform(dst[:], b[:], shift)
}

// transform64 is transform32 for 64 values.
func transform64(dst, src *[64]int32) {
	var a, b [64]int32
	shift := reduce(a[:], src[:])

	sumPairs(b[:32], a[:])
	sumLastPairs(b[32:], a[:])
	limitAll(b[:])

	sumPairs(a[:16], b[:32])
	sumLastPairs(a[16:32], b[:32])
	takeEven(a[32:48], b[32:])
	sumOdd(a[48:], b[32:])
	limitAll(a[:])

	sumPairs(b[:8], a[:16])
	sumLastPairs(b[8:16], a[:16])
	for i := 16; i < 64; i += 16 {
		takeEven(b[i:i+8], a[i:i+16])
		sumOdd(b[i+8:i+16], a[i:i+16])
	}
	limitAll(b[:])

	transformEven(block(a[:], 0), block(b[:], 0))
	for i := 1; i < 8; i++ {
		transformOdd(block(a[:], i), block(b[:], i))
	}
	limitAll(a[:])

	joinEven(b[:16], a[:16], sumFactors16[:])
	for i := 16; i < 64; i += 16 {
		joinOdd(b[i:i+16], a[i:i+16], oddFactors16[:])
	}
	limitAll(b[:])

	joinEven(a[:32], b[:32], sumFactors32[:])
	joinOdd(a[32:], b[32:], oddFactors32[:])
	limitAll(a[:])

	joinEven(b[:], a[:], lastFactors64[:])
	finishTransform(dst[:], b[:], shift)
}
