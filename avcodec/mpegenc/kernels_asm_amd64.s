// MPEG-1, MPEG-2 and MPEG-4 encoders: assembly code for the quantizer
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

// Ported from libavcodec/mpegvideo_enc.c in FFmpeg 9.1.

//go:build ffasm && goexperiment.simd

#include "textflag.h"

// QUANTIZE quantizes eight coefficients in v. The absolute levels are in even, with odd as a temporary register.
#define QUANTIZE(from, factor, v, even, odd) \
	VPMOVSXWD from, v; VPABSD v, Y0; VMOVDQU factor, Y1; \
	VPMULUDQ Y0, Y1, even; VPSRLQ $32, Y0, Y0; VPSRLQ $32, Y1, Y1; VPMULUDQ Y0, Y1, odd; \
	VPADDQ Y15, even, even; VPADDQ Y15, odd, odd; \
	VPCMPGTQ Y14, even, Y0; VPCMPGTQ Y14, odd, Y1; VPSRLQ $21, even, even; VPSRLQ $21, odd, odd; \
	VPAND Y0, even, even; VPAND Y1, odd, odd; VPSLLQ $32, odd, odd; VPOR odd, even, even; VPOR even, Y13, Y13; \
	VPSIGND v, even, even; VPAND Y12, even, even

// func quantizeAllAsm(b *block, factors *[64]int32, bias int64, ranks *[64]uint8) (rank, all int)
TEXT ·quantizeAllAsm(SB), NOSPLIT, $0-48
	MOVQ b+0(FP), DI
	MOVQ factors+8(FP), SI
	VPBROADCASTQ bias+16(FP), Y15
	MOVQ ranks+24(FP), R8
	MOVL $0x1FFFFF, AX
	VMOVQ AX, X14
	VPBROADCASTQ X14, Y14
	MOVL $0xFFFF, AX
	VMOVD AX, X12
	VPBROADCASTD X12, Y12
	VPXOR Y13, Y13, Y13
	VPXOR Y11, Y11, Y11
	VPXOR Y10, Y10, Y10
	MOVQ $4, CX
loop:
	QUANTIZE(0(DI), 0(SI), Y2, Y3, Y4)
	QUANTIZE(16(DI), 32(SI), Y5, Y6, Y7)
	VPACKUSDW Y6, Y3, Y3
	VPERMQ $0xD8, Y3, Y3
	VMOVDQU Y3, (DI)
	VPCMPEQW Y10, Y3, Y3
	VPMOVZXBW (R8), Y4
	VPANDN Y4, Y3, Y3
	VPMAXUW Y3, Y11, Y11
	ADDQ $32, DI
	ADDQ $64, SI
	ADDQ $16, R8
	DECQ CX
	JNZ loop
	VEXTRACTI128 $1, Y11, X0
	VPMAXUW X0, X11, X0
	VPCMPEQW X1, X1, X1
	VPXOR X1, X0, X0
	VPHMINPOSUW X0, X0
	VMOVD X0, AX
	NOTL AX
	MOVWLZX AX, AX
	MOVQ AX, rank+32(FP)
	VEXTRACTI128 $1, Y13, X0
	VPOR X0, X13, X0
	VPSRLDQ $8, X0, X1
	VPOR X0, X1, X0
	VPSRLQ $32, X0, X1
	VPOR X0, X1, X0
	VMOVD X0, AX
	MOVQ AX, all+40(FP)
	VZEROUPPER
	RET
