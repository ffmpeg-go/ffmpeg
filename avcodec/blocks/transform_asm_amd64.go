// Block operations: assembly code for the transforms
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

//go:build ffasm && goexperiment.simd

package blocks

import "simd/archsimd"

// linePairs has the lines that are together in a vector of the assembly code.
type linePairs [4][2]int

var (
	forwardPairs = linePairs{{0, 7}, {4, 3}, {1, 6}, {5, 2}}
	inversePairs = linePairs{{0, 2}, {4, 6}, {1, 3}, {5, 7}}

	// forwardFactors has the factors of [forwardLine] for each result, as one sum of products.
	forwardFactors = pairFactors(&forwardPairs, [8][8]int16{
		{1 << 13, 1 << 13, 1 << 13, 1 << 13, 1 << 13, 1 << 13, 1 << 13, 1 << 13},
		mirror(fix1501-fix0899-fix0390+fix1175, fix1175, fix1175-fix0390, fix1175-fix0899, -1),
		mirror(fix0541+fix0765, fix0541, -fix0541, -fix0541-fix0765, 1),
		mirror(fix1175, fix3072-fix2562-fix1961+fix1175, fix1175-fix2562, fix1175-fix1961, -1),
		mirror(1<<13, -1<<13, -1<<13, 1<<13, 1),
		mirror(fix1175-fix0390, fix1175-fix2562, fix2053-fix2562-fix0390+fix1175, fix1175, -1),
		mirror(fix0541, fix0541-fix1847, fix1847-fix0541, -fix0541, 1),
		mirror(fix1175-fix0899, fix1175-fix1961, fix1175, fix0298-fix0899-fix1961+fix1175, -1),
	})
	// inverseFactors has the factors of [inverseLine] for the first four results. The other results have the same factors with
	// a different sign for the odd lines.
	inverseFactors = pairFactors(&inversePairs, [4][8]int16{
		{w4, w1, w2, w3, w4, w5, w6, w7},
		{w4, w3, w6, -w7, -w4, -w1, -w2, -w5},
		{w4, w5, -w6, -w1, -w4, w7, w2, w3},
		{w4, w7, -w2, -w5, w4, w3, -w6, -w1},
	})
)

// mirror returns eight factors. The last four are the first four in the opposite order.
//
// Parameters:
//   - a, b, c, d: the first four factors.
//   - sign: 1, or -1 to change the sign of the last four.
func mirror(a, b, c, d, sign int16) [8]int16 {
	return [8]int16{a, b, c, d, sign * d, sign * c, sign * b, sign * a}
}

// pairFactors puts factors in the order of the vectors in the assembly code.
//
// Parameters:
//   - pairs: the lines in each vector.
//   - factors: the factors of the eight lines, for each result.
func pairFactors[T [4][8]int16 | [8][8]int16](pairs *linePairs, factors T) *[8][4][16]int16 {
	list := new([8][4][16]int16)
	for result := range len(factors) {
		for i, pair := range pairs {
			for column := range 16 {
				list[result][i][column] = factors[result][pair[column&1]]
			}
		}
	}
	return list
}

// forwardDCTAsm is [forwardDCT] in assembly.
//
// The results can be different if a value in the block has more than 11 bits. Pixels and their differences have only 9 bits.
//
// Parameters:
//   - b: the block.
//   - factors: forwardFactors.
//
//go:noescape
func forwardDCTAsm(b *Block, factors *[8][4][16]int16)

// inverseDCTAsm is [inverseDCT] in assembly.
//
// Parameters:
//   - b: the block.
//   - factors: inverseFactors.
//
//go:noescape
func inverseDCTAsm(b *Block, factors *[8][4][16]int16)

// addTransforms adds the assembly code to the tables of functions.
func addTransforms() {
	hasAVX2 := archsimd.X86.AVX2()
	Forward.Add("asm", func(b *Block) { forwardDCTAsm(b, forwardFactors) }, hasAVX2)
	Inverse.Add("asm", func(b *Block) { inverseDCTAsm(b, inverseFactors) }, hasAVX2)
}
