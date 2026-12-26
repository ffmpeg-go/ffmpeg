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

#include "textflag.h"

// The transforms calculate each result as a sum of eight products. PMADDWD makes two products and their sum in one step, thus
// the code keeps the values of two lines in pairs of 16-bit words. "Pair a, b" is a vector with the words a0 b0 a1 b1 and so
// on, for eight columns. AX is the address of the factors, and Y15 has the value that rounds the results.

// LOADPAIR reads two lines of the block as pairs.
#define LOADPAIR(at, to, t) \
	VPMOVZXWD at(DI), to       \
	VPMOVZXWD (at+16)(DI), t   \
	VPSLLD    $16, t, t        \
	VPOR      t, to, to

// LOAD reads the block to Y4, Y5, Y6 and Y7.
#define LOAD \
	LOADPAIR(0, Y4, Y8)  \
	LOADPAIR(32, Y5, Y8) \
	LOADPAIR(64, Y6, Y8) \
	LOADPAIR(96, Y7, Y8)

// STOREPAIR writes a pair as two lines of the block. Y9 has the order of the bytes.
#define STOREPAIR(from, at) \
	VPSHUFB Y9, from, from        \
	VPERMQ  $0xD8, from, from     \
	VMOVDQU from, at(DI)

// STORE writes Y4, Y5, Y6 and Y7 to the block.
#define STORE \
	VBROADCASTI128 splitPairs<>(SB), Y9 \
	STOREPAIR(Y4, 0)  \
	STOREPAIR(Y5, 32) \
	STOREPAIR(Y6, 64) \
	STOREPAIR(Y7, 96)

// TRANSPOSE changes the pairs in Y4 to Y7 to columns. Then the halves of Y8 have the columns 0 and 4, those of Y9 have 1 and 5,
// those of Y10 have 2 and 6, and those of Y11 have 3 and 7.
#define TRANSPOSE \
	VPUNPCKLDQ  Y5, Y4, Y0    \
	VPUNPCKHDQ  Y5, Y4, Y1    \
	VPUNPCKLDQ  Y7, Y6, Y2    \
	VPUNPCKHDQ  Y7, Y6, Y3    \
	VPUNPCKLQDQ Y2, Y0, Y8    \
	VPUNPCKHQDQ Y2, Y0, Y9    \
	VPUNPCKLQDQ Y3, Y1, Y10   \
	VPUNPCKHQDQ Y3, Y1, Y11

// JOIN makes two pairs from the halves of a and b.
#define JOIN(a, b, first, second, t) \
	VPUNPCKLWD b, a, t              \
	VPUNPCKHWD b, a, second         \
	VPERM2I128 $0x20, second, t, first  \
	VPERM2I128 $0x31, second, t, second

// MERGE makes a pair from the 32-bit results in a and b. SHIFT is the shift for a, and UP is the instruction and the shift that
// puts the same bits of b in the upper word.
#define MERGE(a, b, SHIFT, UP, count) \
	VPSRAD   $SHIFT, a, a  \
	UP       $count, b, b  \
	VPBLENDW $0xAA, b, a, a

// SUM4 calculates the sum of the products of all pairs.
#define SUM4(at, to, t) \
	VPMADDWD (at)(AX), Y0, to     \
	VPMADDWD (at+32)(AX), Y1, t   \
	VPADDD   t, to, to            \
	VPMADDWD (at+64)(AX), Y2, t   \
	VPADDD   t, to, to            \
	VPMADDWD (at+96)(AX), Y3, t   \
	VPADDD   t, to, to            \
	VPADDD   Y15, to, to

// FORWARDPAIR calculates two lines of the forward transform.
#define FORWARDPAIR(at, to, SHIFT, UP, count) \
	SUM4(at, to, Y13)                \
	SUM4(at+128, Y14, Y13)           \
	MERGE(to, Y14, SHIFT, UP, count)

// FORWARD calculates one direction of the forward transform. The pairs are 0 and 7, 4 and 3, 1 and 6, 5 and 2.
#define FORWARD(SHIFT, UP, count) \
	TRANSPOSE                              \
	VPERM2I128 $1, Y11, Y11, Y11           \
	VPERM2I128 $1, Y10, Y10, Y10           \
	JOIN(Y8, Y11, Y0, Y1, Y12)             \
	JOIN(Y9, Y10, Y2, Y3, Y12)             \
	FORWARDPAIR(0, Y4, SHIFT, UP, count)   \
	FORWARDPAIR(256, Y5, SHIFT, UP, count) \
	FORWARDPAIR(512, Y6, SHIFT, UP, count) \
	FORWARDPAIR(768, Y7, SHIFT, UP, count)

// INVERSEPAIR calculates two lines of the inverse transform before the shift. They are at the same distance from the two ends.
#define INVERSEPAIR(at, first, last) \
	VPMADDWD (at)(AX), Y0, first     \
	VPMADDWD (at+32)(AX), Y1, Y12    \
	VPADDD   Y12, first, first       \
	VPADDD   Y15, first, first       \
	VPMADDWD (at+64)(AX), Y2, Y13    \
	VPMADDWD (at+96)(AX), Y3, Y12    \
	VPADDD   Y12, Y13, Y13           \
	VPSUBD   Y13, first, last        \
	VPADDD   Y13, first, first

// INVERSE calculates one direction of the inverse transform. The pairs are 0 and 2, 4 and 6, 1 and 3, 5 and 7.
#define INVERSE(SHIFT, UP, count) \
	TRANSPOSE                         \
	JOIN(Y8, Y10, Y0, Y1, Y12)        \
	JOIN(Y9, Y11, Y2, Y3, Y12)        \
	INVERSEPAIR(0, Y4, Y11)           \
	INVERSEPAIR(128, Y5, Y10)         \
	INVERSEPAIR(256, Y6, Y9)          \
	INVERSEPAIR(384, Y7, Y8)          \
	MERGE(Y4, Y5, SHIFT, UP, count)   \
	MERGE(Y6, Y7, SHIFT, UP, count)   \
	MERGE(Y8, Y9, SHIFT, UP, count)   \
	MERGE(Y10, Y11, SHIFT, UP, count) \
	VMOVDQA Y6, Y5                    \
	VMOVDQA Y8, Y6                    \
	VMOVDQA Y10, Y7

// ROUND puts a 32-bit value in all elements of Y15.
#define ROUND(value) \
	MOVL $value, CX   \
	VMOVD CX, X15     \
	VPBROADCASTD X15, Y15

DATA splitPairs<>+0(SB)/8, $0x0D0C090805040100
DATA splitPairs<>+8(SB)/8, $0x0F0E0B0A07060302
GLOBL splitPairs<>(SB), RODATA|NOPTR, $16

// func forwardDCTAsm(b *block, factors *[8][4][16]int16)
TEXT ·forwardDCTAsm(SB), NOSPLIT, $0-16
	MOVQ b+0(FP), DI
	MOVQ factors+8(FP), AX
	LOAD
	ROUND(0x100)
	FORWARD(9, VPSLLD, 7)
	ROUND(0x10000)
	FORWARD(17, VPSRAD, 1)
	STORE
	VZEROUPPER
	RET

// func inverseDCTAsm(b *block, factors *[8][4][16]int16)
TEXT ·inverseDCTAsm(SB), NOSPLIT, $0-16
	MOVQ b+0(FP), DI
	MOVQ factors+8(FP), AX
	LOAD
	ROUND(0x400)
	INVERSE(11, VPSLLD, 5)

	// A row that has only the first coefficient has a different result: this coefficient, multiplied by 8.
	VPSLLD    $19, Y0, Y8
	VPSRLD    $16, Y8, Y9
	VPOR      Y9, Y8, Y8
	VPSRLD    $16, Y0, Y0
	VPOR      Y0, Y1, Y1
	VPOR      Y2, Y3, Y3
	VPOR      Y1, Y3, Y3
	VPXOR     Y1, Y1, Y1
	VPCMPEQD  Y1, Y3, Y3
	VPBLENDVB Y3, Y8, Y4, Y4
	VPBLENDVB Y3, Y8, Y5, Y5
	VPBLENDVB Y3, Y8, Y6, Y6
	VPBLENDVB Y3, Y8, Y7, Y7

	ROUND(0x7ffe0) // This is (1<<19)/w4*w4.
	INVERSE(20, VPSRAD, 4)
	STORE
	VZEROUPPER
	RET
