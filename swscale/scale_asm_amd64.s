// Assembly code for the picture scaler
// Copyright (C) 2001-2012 Michael Niedermayer <michaelni@gmx.at>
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

// The algorithms come from libswscale/x86/scale_avx2.asm and output.asm in FFmpeg 9.1.

//go:build ffasm && goexperiment.simd

#include "textflag.h"

// FOUR reads four samples from each of four positions.
//   - at: the offset of the first position in the list at R8. The source is at SI.
//   - to: gets the 16 samples.
#define FOUR(at, to) \
	MOVLQSX (at)(R8), AX             \
	MOVLQSX (at+4)(R8), BX           \
	MOVLQSX (at+8)(R8), CX           \
	MOVLQSX (at+12)(R8), DX          \
	VMOVD   (SI)(AX*1), to           \
	VPINSRD $1, (SI)(BX*1), to, to   \
	VPINSRD $2, (SI)(CX*1), to, to   \
	VPINSRD $3, (SI)(DX*1), to, to

// TWO reads eight samples from each of two positions and multiplies them by the coefficients.
//   - at: the offset of the first position in the list at R8.
//   - filter: the offset of the coefficients at R9.
//   - small, to: one register. It gets four parts of the first sum and four parts of the second sum.
#define TWO(at, filter, small, to) \
	MOVLQSX   (at)(R8), AX             \
	MOVLQSX   (at+4)(R8), BX           \
	VMOVQ     (SI)(AX*1), small        \
	VMOVHPS   (SI)(BX*1), small, small \
	VPMOVZXBW small, to                \
	VPMADDWD  (filter)(R9), to, to

// MIXPAIR adds the products of two rows and their coefficients to the sums in Y4 and Y5.
//   - R10 has the address of the slices of the rows, AX has the position in a row.
//   - the coefficients are at R11.
#define MIXPAIR \
	MOVQ         (R10), BX           \
	MOVQ         24(R10), DX         \
	VMOVDQU      (BX)(AX*2), Y0      \
	VMOVDQU      (DX)(AX*2), Y1      \
	VPBROADCASTD (R11), Y2           \
	VPUNPCKLWD   Y1, Y0, Y3          \
	VPUNPCKHWD   Y1, Y0, Y0          \
	VPMADDWD     Y2, Y3, Y3          \
	VPMADDWD     Y2, Y0, Y0          \
	VPADDD       Y3, Y4, Y4          \
	VPADDD       Y0, Y5, Y5

// func scaleShortAsm(dst *int16, src *uint8, positions *int32, filters *int16, groups int, shift int)
TEXT ·scaleShortAsm(SB), NOSPLIT, $0-48
	MOVQ  dst+0(FP), DI
	MOVQ  src+8(FP), SI
	MOVQ  positions+16(FP), R8
	MOVQ  filters+24(FP), R9
	MOVQ  groups+32(FP), R12
	VMOVQ shift+40(FP), X15

short:
	FOUR(0, X0)
	FOUR(16, X1)
	VPMOVZXBW    X0, Y0
	VPMOVZXBW    X1, Y1
	VPMADDWD     (R9), Y0, Y0
	VPMADDWD     32(R9), Y1, Y1
	VPHADDD      Y1, Y0, Y0    // The samples 0, 1, 4, 5, 2, 3, 6, 7.
	VPERMQ       $0xD8, Y0, Y0
	VPSRAD       X15, Y0, Y0
	VEXTRACTI128 $1, Y0, X1
	VPACKSSDW    X1, X0, X0
	VMOVDQU      X0, (DI)
	ADDQ         $16, DI
	ADDQ         $32, R8
	ADDQ         $64, R9
	DECQ         R12
	JNZ          short
	VZEROUPPER
	RET

// func scaleEightAsm(dst *int16, src *uint8, positions *int32, filters *int16, groups int, shift int)
TEXT ·scaleEightAsm(SB), NOSPLIT, $0-48
	MOVQ  dst+0(FP), DI
	MOVQ  src+8(FP), SI
	MOVQ  positions+16(FP), R8
	MOVQ  filters+24(FP), R9
	MOVQ  groups+32(FP), R12
	VMOVQ shift+40(FP), X15

eight:
	TWO(0, 0, X0, Y0)
	TWO(8, 32, X1, Y1)
	TWO(16, 64, X2, Y2)
	TWO(24, 96, X3, Y3)
	VPHADDD      Y1, Y0, Y0
	VPHADDD      Y3, Y2, Y2
	VPHADDD      Y2, Y0, Y0   // The samples 0, 2, 4, 6, 1, 3, 5, 7.
	VPSRAD       X15, Y0, Y0
	VEXTRACTI128 $1, Y0, X1
	VPUNPCKLDQ   X1, X0, X2
	VPUNPCKHDQ   X1, X0, X3
	VPACKSSDW    X3, X2, X0
	VMOVDQU      X0, (DI)
	ADDQ         $16, DI
	ADDQ         $32, R8
	SUBQ         $-128, R9
	DECQ         R12
	JNZ          eight
	VZEROUPPER
	RET

// func mixBytesAsm(dst *uint8, lines *[]int16, filter *int16, bias *[8]int32, size, width, shift int)
TEXT ·mixBytesAsm(SB), NOSPLIT, $0-56
	MOVQ           dst+0(FP), DI
	MOVQ           lines+8(FP), R8
	MOVQ           filter+16(FP), R9
	MOVQ           bias+24(FP), CX
	MOVQ           size+32(FP), R12
	MOVQ           width+40(FP), R13
	VMOVQ          shift+48(FP), X15
	VBROADCASTI128 (CX), Y13
	VBROADCASTI128 16(CX), Y14
	XORQ           AX, AX

mixGroup:
	VMOVDQA Y13, Y4
	VMOVDQA Y14, Y5
	MOVQ    R8, R10
	MOVQ    R9, R11
	MOVQ    R12, CX
	SUBQ    $2, CX
	JLT     mixLast

mixPairs:
	MIXPAIR
	ADDQ $48, R10
	ADDQ $4, R11
	SUBQ $2, CX
	JGE  mixPairs

mixLast:
	CMPQ         CX, $-1
	JNE          mixStore
	MOVQ         (R10), BX
	MOVWLZX      (R11), DX
	VMOVD        DX, X2
	VPBROADCASTD X2, Y2
	VPXOR        Y1, Y1, Y1
	VMOVDQU      (BX)(AX*2), Y0
	VPUNPCKLWD   Y1, Y0, Y3
	VPUNPCKHWD   Y1, Y0, Y0
	VPMADDWD     Y2, Y3, Y3
	VPMADDWD     Y2, Y0, Y0
	VPADDD       Y3, Y4, Y4
	VPADDD       Y0, Y5, Y5

mixStore:
	VPSRAD       X15, Y4, Y4
	VPSRAD       X15, Y5, Y5
	VPACKSSDW    Y5, Y4, Y4
	VEXTRACTI128 $1, Y4, X5
	VPACKUSWB    X5, X4, X4
	VMOVDQU      X4, (DI)(AX*1)
	ADDQ         $16, AX
	CMPQ         AX, R13
	JLT          mixGroup
	VZEROUPPER
	RET
