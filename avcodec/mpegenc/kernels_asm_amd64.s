// MPEG-1, MPEG-2 and MPEG-4 encoders: assembly code for pixels and the quantizer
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

// Ported from libavcodec/x86/me_cmp.asm, hpeldsp.asm and qpeldsp.asm in FFmpeg 9.1.

//go:build ffasm && goexperiment.simd

#include "textflag.h"

// The macros are before the first function, because "go vet" examines the names of the parameters in the text after a function.

// All functions have the same registers: SI is the source, DI is the other block, DX is the distance between two rows, CX is
// the number of groups, and R8 is the source one row below.

// GROUP16 and GROUP8 read a group of 16 pixels: one row, or two rows with 8 pixels. NEXT16 and NEXT8 go to the next group.
#define GROUP16(base, x, to) VMOVDQU x(base), to
#define GROUP8(base, x, to) VMOVQ x(base), to; VPINSRQ $1, x(base)(DX*1), to, to
#define PUT16(from) VMOVDQU from, (DI)
#define PUT8(from) VMOVQ from, (DI); VPEXTRQ $1, from, (DI)(DX*1)
#define NEXT16 ADDQ DX, SI; ADDQ DX, DI; ADDQ DX, R8
#define NEXT8 LEAQ (SI)(DX*2), SI; LEAQ (DI)(DX*2), DI; LEAQ (R8)(DX*2), R8

// POSITION0 to POSITION3 calculate one group in X0. X6 has the value one in each byte.
#define POSITION0(group) group(SI, 0, X0)
#define POSITION1(group) group(SI, 0, X0); group(SI, 1, X1); VPAVGB X1, X0, X0
#define POSITION2(group) group(SI, 0, X0); group(R8, 0, X1); VPAVGB X1, X0, X0
#define POSITION3(group) \
	group(SI, 0, X0); group(SI, 1, X1); group(R8, 0, X2); group(R8, 1, X3); \
	VPXOR X0, X1, X4; VPXOR X2, X3, X5; VPAVGB X1, X0, X0; VPAVGB X3, X2, X2; \
	VPOR X4, X5, X4; VPXOR X0, X2, X5; VPAND X4, X5, X4; VPAND X6, X4, X4; \
	VPAVGB X2, X0, X0; VPSUBB X4, X0, X0

// START reads the parameters.
#define START \
	MOVQ dst+0(FP), DI; MOVQ src+8(FP), SI; MOVQ stride+16(FP), DX; MOVQ groups+24(FP), CX; \
	LEAQ (SI)(DX*1), R8; VPCMPEQB X6, X6, X6; VPABSB X6, X6

#define MOVE(position, group, put, next) \
	START; \
loop: \
	position(group); \
	put(X0); \
	next; \
	DECQ CX; \
	JNZ loop; \
	VZEROUPPER; \
	RET

#define AVERAGE(position, group, put, next) \
	START; \
loop: \
	position(group); \
	group(DI, 0, X1); \
	VPAVGB X1, X0, X0; \
	put(X0); \
	next; \
	DECQ CX; \
	JNZ loop; \
	VZEROUPPER; \
	RET

#define SAD(position, group, next) \
	START; \
	VPXOR X7, X7, X7; \
loop: \
	position(group); \
	group(DI, 0, X1); \
	VPSADBW X1, X0, X0; \
	VPADDQ X0, X7, X7; \
	next; \
	DECQ CX; \
	JNZ loop; \
	VPUNPCKHQDQ X7, X7, X0; \
	VPADDQ X0, X7, X7; \
	VMOVQ X7, ret+32(FP); \
	VZEROUPPER; \
	RET

DATA factors<>+0(SB)/4, $0x03FF03FF
DATA factors<>+4(SB)/4, $0x14FA14FA
DATA factors<>+8(SB)/4, $0xFA14FA14
DATA factors<>+12(SB)/4, $0xFF03FF03
GLOBL factors<>(SB), RODATA|NOPTR, $16

// FILTERSTART reads the factors and the bias of the filter for quarter pixels.
#define FILTERSTART \
	VPBROADCASTD factors<>+0(SB), Y8; VPBROADCASTD factors<>+4(SB), Y9; \
	VPBROADCASTD factors<>+8(SB), Y10; VPBROADCASTD factors<>+12(SB), Y11

// ROW16 and ROW8 read the pixels for [lowpassRows]. They do not read more than one pixel after the block.
#define ROW16 VMOVDQU (SI), X0; VINSERTI128 $1, 1(SI), Y0, Y0
#define ROW8 VMOVQ (SI), X0; VPINSRB $8, 8(SI), X0, X0

// FINISH changes the sums in Y1 to pixels and writes them.
#define FINISH(store) \
	VPADDW Y1, Y7, Y1; VPSRAW $5, Y1, Y1; VEXTRACTI128 $1, Y1, X2; VPACKUSWB X2, X1, X1; store X1, (DI)

#define FILTERROWS(row, store) \
	MOVQ dst+0(FP), DI; \
	MOVQ src+8(FP), SI; \
	MOVQ stride+16(FP), DX; \
	MOVQ height+24(FP), CX; \
	MOVQ order+32(FP), R9; \
	VPBROADCASTW round+40(FP), Y7; \
	FILTERSTART; \
	VMOVDQU 0(R9), Y12; \
	VMOVDQU 32(R9), Y13; \
	VMOVDQU 64(R9), Y14; \
	VMOVDQU 96(R9), Y15; \
loop: \
	row; \
	VPSHUFB Y12, Y0, Y1; \
	VPSHUFB Y13, Y0, Y2; \
	VPSHUFB Y14, Y0, Y3; \
	VPSHUFB Y15, Y0, Y4; \
	VPMADDUBSW Y8, Y1, Y1; \
	VPMADDUBSW Y9, Y2, Y2; \
	VPMADDUBSW Y10, Y3, Y3; \
	VPMADDUBSW Y11, Y4, Y4; \
	VPADDW Y1, Y2, Y1; \
	VPADDW Y3, Y4, Y3; \
	VPADDW Y1, Y3, Y1; \
	FINISH(store); \
	ADDQ DX, SI; \
	ADDQ $16, DI; \
	DECQ CX; \
	JNZ loop; \
	VZEROUPPER; \
	RET

// COPYROW copies a row on the stack.
#define COPYROW(from, to) VMOVDQU from(AX), Y0; VMOVDQU Y0, to(AX)

// The stack has the rows as 16-bit values, with three rows of the mirror before and after them. The first loop reads them. The
// second loop puts the pixels of the subsequent row in the upper bytes. Then each value has two adjacent pixels of a column.
#define FILTERCOLUMNS(width, words, store) \
	MOVQ dst+0(FP), DI; \
	MOVQ src+8(FP), SI; \
	MOVQ stride+16(FP), DX; \
	VPBROADCASTW round+24(FP), Y7; \
	FILTERSTART; \
	LEAQ rows-736(SP), AX; \
	MOVQ $(width+1), CX; \
read: \
	VPMOVZXBW (SI), words; \
	VMOVDQU Y0, 96(AX); \
	ADDQ DX, SI; \
	ADDQ $32, AX; \
	DECQ CX; \
	JNZ read; \
	COPYROW(64, 96); \
	COPYROW(32, 128); \
	COPYROW(0, 160); \
	LEAQ rows-736(SP), AX; \
	COPYROW(96, 64); \
	COPYROW(128, 32); \
	COPYROW(160, 0); \
	MOVQ $(width+6), CX; \
	VMOVDQU (AX), Y0; \
join: \
	VMOVDQU 32(AX), Y1; \
	VPSLLW $8, Y1, Y2; \
	VPOR Y0, Y2, Y2; \
	VMOVDQU Y2, (AX); \
	VMOVDQA Y1, Y0; \
	ADDQ $32, AX; \
	DECQ CX; \
	JNZ join; \
	LEAQ rows-736(SP), AX; \
	MOVQ $width, CX; \
loop: \
	VMOVDQU 0(AX), Y1; \
	VMOVDQU 64(AX), Y2; \
	VMOVDQU 128(AX), Y3; \
	VMOVDQU 192(AX), Y4; \
	VPMADDUBSW Y8, Y1, Y1; \
	VPMADDUBSW Y9, Y2, Y2; \
	VPMADDUBSW Y10, Y3, Y3; \
	VPMADDUBSW Y11, Y4, Y4; \
	VPADDW Y1, Y2, Y1; \
	VPADDW Y3, Y4, Y3; \
	VPADDW Y1, Y3, Y1; \
	FINISH(store); \
	ADDQ $32, AX; \
	ADDQ $16, DI; \
	DECQ CX; \
	JNZ loop; \
	VZEROUPPER; \
	RET

// AVERAGEBLOCKS calculates the average of two blocks. X6 has all bits set to round down.
#define AVERAGEBLOCKS(load) \
	MOVQ dst+0(FP), DI; \
	MOVQ dstStride+8(FP), DX; \
	MOVQ a+16(FP), SI; \
	MOVQ aStride+24(FP), R8; \
	MOVQ b+32(FP), R9; \
	MOVQ bStride+40(FP), R10; \
	MOVQ height+48(FP), CX; \
	VPBROADCASTB flip+56(FP), X6; \
loop: \
	load (SI), X0; \
	load (R9), X1; \
	VPXOR X6, X0, X0; \
	VPXOR X6, X1, X1; \
	VPAVGB X1, X0, X0; \
	VPXOR X6, X0, X0; \
	load X0, (DI); \
	ADDQ DX, DI; \
	ADDQ R8, SI; \
	ADDQ R10, R9; \
	DECQ CX; \
	JNZ loop; \
	VZEROUPPER; \
	RET

// QUANTIZE quantizes eight coefficients in v. The absolute levels are in even, with odd as a temporary register.
#define QUANTIZE(from, factor, v, even, odd) \
	VPMOVSXWD from, v; VPABSD v, Y0; VMOVDQU factor, Y1; \
	VPMULUDQ Y0, Y1, even; VPSRLQ $32, Y0, Y0; VPSRLQ $32, Y1, Y1; VPMULUDQ Y0, Y1, odd; \
	VPADDQ Y15, even, even; VPADDQ Y15, odd, odd; \
	VPCMPGTQ Y14, even, Y0; VPCMPGTQ Y14, odd, Y1; VPSRLQ $21, even, even; VPSRLQ $21, odd, odd; \
	VPAND Y0, even, even; VPAND Y1, odd, odd; VPSLLQ $32, odd, odd; VPOR odd, even, even; VPOR even, Y13, Y13; \
	VPSIGND v, even, even; VPAND Y12, even, even

TEXT ·moveAsm160(SB), NOSPLIT, $0-32
	MOVE(POSITION0, GROUP16, PUT16, NEXT16)

TEXT ·moveAsm161(SB), NOSPLIT, $0-32
	MOVE(POSITION1, GROUP16, PUT16, NEXT16)

TEXT ·moveAsm162(SB), NOSPLIT, $0-32
	MOVE(POSITION2, GROUP16, PUT16, NEXT16)

TEXT ·moveAsm163(SB), NOSPLIT, $0-32
	MOVE(POSITION3, GROUP16, PUT16, NEXT16)

TEXT ·moveAsm80(SB), NOSPLIT, $0-32
	MOVE(POSITION0, GROUP8, PUT8, NEXT8)

TEXT ·moveAsm81(SB), NOSPLIT, $0-32
	MOVE(POSITION1, GROUP8, PUT8, NEXT8)

TEXT ·moveAsm82(SB), NOSPLIT, $0-32
	MOVE(POSITION2, GROUP8, PUT8, NEXT8)

TEXT ·moveAsm83(SB), NOSPLIT, $0-32
	MOVE(POSITION3, GROUP8, PUT8, NEXT8)

TEXT ·averageAsm160(SB), NOSPLIT, $0-32
	AVERAGE(POSITION0, GROUP16, PUT16, NEXT16)

TEXT ·averageAsm161(SB), NOSPLIT, $0-32
	AVERAGE(POSITION1, GROUP16, PUT16, NEXT16)

TEXT ·averageAsm162(SB), NOSPLIT, $0-32
	AVERAGE(POSITION2, GROUP16, PUT16, NEXT16)

TEXT ·averageAsm163(SB), NOSPLIT, $0-32
	AVERAGE(POSITION3, GROUP16, PUT16, NEXT16)

TEXT ·averageAsm80(SB), NOSPLIT, $0-32
	AVERAGE(POSITION0, GROUP8, PUT8, NEXT8)

TEXT ·averageAsm81(SB), NOSPLIT, $0-32
	AVERAGE(POSITION1, GROUP8, PUT8, NEXT8)

TEXT ·averageAsm82(SB), NOSPLIT, $0-32
	AVERAGE(POSITION2, GROUP8, PUT8, NEXT8)

TEXT ·averageAsm83(SB), NOSPLIT, $0-32
	AVERAGE(POSITION3, GROUP8, PUT8, NEXT8)

TEXT ·sadAsm160(SB), NOSPLIT, $0-40
	SAD(POSITION0, GROUP16, NEXT16)

TEXT ·sadAsm161(SB), NOSPLIT, $0-40
	SAD(POSITION1, GROUP16, NEXT16)

TEXT ·sadAsm162(SB), NOSPLIT, $0-40
	SAD(POSITION2, GROUP16, NEXT16)

TEXT ·sadAsm163(SB), NOSPLIT, $0-40
	SAD(POSITION3, GROUP16, NEXT16)

TEXT ·sadAsm80(SB), NOSPLIT, $0-40
	SAD(POSITION0, GROUP8, NEXT8)

TEXT ·sadAsm81(SB), NOSPLIT, $0-40
	SAD(POSITION1, GROUP8, NEXT8)

TEXT ·sadAsm82(SB), NOSPLIT, $0-40
	SAD(POSITION2, GROUP8, NEXT8)

TEXT ·sadAsm83(SB), NOSPLIT, $0-40
	SAD(POSITION3, GROUP8, NEXT8)

// func filterRowsAsm16(dst, src unsafe.Pointer, stride, height int, order *rowOrder, round int)
TEXT ·filterRowsAsm16(SB), NOSPLIT, $0-48
	FILTERROWS(ROW16, VMOVDQU)

TEXT ·filterRowsAsm8(SB), NOSPLIT, $0-48
	FILTERROWS(ROW8, VMOVQ)

// func filterColumnsAsm16(dst, src unsafe.Pointer, stride, round int)
TEXT ·filterColumnsAsm16(SB), NOSPLIT, $736-32
	FILTERCOLUMNS(16, Y0, VMOVDQU)

TEXT ·filterColumnsAsm8(SB), NOSPLIT, $736-32
	FILTERCOLUMNS(8, X0, VMOVQ)

TEXT ·averageBlocksAsm16(SB), NOSPLIT, $0-64
	AVERAGEBLOCKS(VMOVDQU)

TEXT ·averageBlocksAsm8(SB), NOSPLIT, $0-64
	AVERAGEBLOCKS(VMOVQ)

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
