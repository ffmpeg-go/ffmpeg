// VP9: assembly code for the interpolation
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

// Ported from libavcodec/x86/vp9mc.asm in FFmpeg 9.1.

//go:build ffasm && goexperiment.simd

#include "textflag.h"

// The positions of the bytes that join the results of the even and the odd columns.
DATA joinHalvesWide<>+0(SB)/8, $0x0B030A0209010800
DATA joinHalvesWide<>+8(SB)/8, $0x0F070E060D050C04
DATA joinHalvesWide<>+16(SB)/8, $0x0B030A0209010800
DATA joinHalvesWide<>+24(SB)/8, $0x0F070E060D050C04
GLOBL joinHalvesWide<>(SB), RODATA|NOPTR, $32

// The positions of the pairs of adjacent samples for 8 columns. Each part of 32 bytes starts two samples later.
DATA pairsOfColumns<>+0(SB)/8, $0x0403030202010100
DATA pairsOfColumns<>+8(SB)/8, $0x0807070606050504
DATA pairsOfColumns<>+16(SB)/8, $0x0403030202010100
DATA pairsOfColumns<>+24(SB)/8, $0x0807070606050504
DATA pairsOfColumns<>+32(SB)/8, $0x0605050404030302
DATA pairsOfColumns<>+40(SB)/8, $0x0A09090808070706
DATA pairsOfColumns<>+48(SB)/8, $0x0605050404030302
DATA pairsOfColumns<>+56(SB)/8, $0x0A09090808070706
DATA pairsOfColumns<>+64(SB)/8, $0x0807070606050504
DATA pairsOfColumns<>+72(SB)/8, $0x0C0B0B0A0A090908
DATA pairsOfColumns<>+80(SB)/8, $0x0807070606050504
DATA pairsOfColumns<>+88(SB)/8, $0x0C0B0B0A0A090908
DATA pairsOfColumns<>+96(SB)/8, $0x0A09090808070706
DATA pairsOfColumns<>+104(SB)/8, $0x0E0D0D0C0C0B0B0A
DATA pairsOfColumns<>+112(SB)/8, $0x0A09090808070706
DATA pairsOfColumns<>+120(SB)/8, $0x0E0D0D0C0C0B0B0A
GLOBL pairsOfColumns<>(SB), RODATA|NOPTR, $128

// ARGUMENTS puts the parameters in registers.
#define ARGUMENTS \
	MOVQ dst+0(FP), DI        \
	MOVQ src+8(FP), SI        \
	MOVQ dstStride+16(FP), R8 \
	MOVQ srcStride+24(FP), R9 \
	MOVQ width+32(FP), R10    \
	MOVQ height+40(FP), CX    \
	MOVQ f+48(FP), AX         \
	MOVBLZX mix+56(FP), DX    \
	VMOVDQU 0(AX), Y12        \
	VMOVDQU 32(AX), Y13       \
	VMOVDQU 64(AX), Y14       \
	VMOVDQU 96(AX), Y15       \
	MOVL $256, AX             \
	VMOVD AX, X11             \
	VPBROADCASTW X11, Y11

// SUM multiplies four vectors of pairs with the filter. The result is in the first one.
#define SUM(a, b, c, d, f0, f1, f2, f3, round) \
	VPMADDUBSW f0, a, a  \
	VPMADDUBSW f1, b, b  \
	VPMADDUBSW f2, c, c  \
	VPMADDUBSW f3, d, d  \
	VPADDW     c, a, a   \
	VPADDW     d, b, b   \
	VPADDSW    b, a, a   \
	VPMULHRSW  round, a, a

// PAIRS_OF_ROWS joins the bytes of 8 rows to pairs. BX is the address of the fifth row, R11 is three strides.
#define PAIRS_OF_ROWS(a, b, c, d, e, f, g, h, t) \
	VMOVDQU (SI), a             \
	VMOVDQU (SI)(R9*1), t       \
	VPUNPCKHBW t, a, e          \
	VPUNPCKLBW t, a, a          \
	VMOVDQU (SI)(R9*2), b       \
	VMOVDQU (SI)(R11*1), t      \
	VPUNPCKHBW t, b, f          \
	VPUNPCKLBW t, b, b          \
	VMOVDQU (BX), c             \
	VMOVDQU (BX)(R9*1), t       \
	VPUNPCKHBW t, c, g          \
	VPUNPCKLBW t, c, c          \
	VMOVDQU (BX)(R9*2), d       \
	VMOVDQU (BX)(R11*1), t      \
	VPUNPCKHBW t, d, h          \
	VPUNPCKLBW t, d, d

// PAIRS_OF_COLUMNS joins the samples in from to pairs for 8 columns in each half of the vector.
#define PAIRS_OF_COLUMNS(from, a, b, c, d) \
	VPSHUFB pairsOfColumns<>+32(SB), from, b \
	VPSHUFB pairsOfColumns<>+64(SB), from, c \
	VPSHUFB pairsOfColumns<>+96(SB), from, d \
	VPSHUFB pairsOfColumns<>+0(SB), from, a

// PAIRS_OF_SHORT_ROWS is PAIRS_OF_ROWS for only the first 8 columns.
#define PAIRS_OF_SHORT_ROWS(a, b, c, d, t) \
	VMOVQ (SI), a             \
	VMOVQ (SI)(R9*1), t       \
	VPUNPCKLBW t, a, a        \
	VMOVQ (SI)(R9*2), b       \
	VMOVQ (SI)(R11*1), t      \
	VPUNPCKLBW t, b, b        \
	VMOVQ (BX), c             \
	VMOVQ (BX)(R9*1), t       \
	VPUNPCKLBW t, c, c        \
	VMOVQ (BX)(R9*2), d       \
	VMOVQ (BX)(R11*1), t      \
	VPUNPCKLBW t, d, d

// STORE writes one row. It first calculates the mean value of the row and the output if DX is not zero.
#define STORE(move, from, t, skip) \
	TESTL  DX, DX      \
	JEQ    skip        \
	move   (DI), t     \
	VPAVGB t, from, from \
skip:                  \
	move   from, (DI)

// NEXT goes to the next row.
#define NEXT(loop) \
	ADDQ R9, SI \
	ADDQ R9, BX \
	ADDQ R8, DI \
	DECQ CX     \
	JNZ  loop   \
	VZEROUPPER  \
	RET

// func filterRowsAsm(dst, src *uint8, dstStride, srcStride, width, height int, f *tapPairs, mix bool)
TEXT ·filterRowsAsm(SB), NOSPLIT, $0-57
	ARGUMENTS
	VMOVDQU joinHalvesWide<>(SB), Y10
	CMPQ R10, $32
	JLT  small

wide:
	VMOVDQU (SI), Y0
	VMOVDQU 2(SI), Y1
	VMOVDQU 4(SI), Y2
	VMOVDQU 6(SI), Y3
	SUM(Y0, Y1, Y2, Y3, Y12, Y13, Y14, Y15, Y11)
	VMOVDQU 1(SI), Y4
	VMOVDQU 3(SI), Y5
	VMOVDQU 5(SI), Y6
	VMOVDQU 7(SI), Y7
	SUM(Y4, Y5, Y6, Y7, Y12, Y13, Y14, Y15, Y11)
	VPACKUSWB Y4, Y0, Y0
	VPSHUFB Y10, Y0, Y0
	STORE(VMOVDQU, Y0, Y1, store32)
	NEXT(wide)

small:
	CMPQ R10, $8
	JLT  loop4
	JEQ  loop8

loop16:
	VMOVDQU     (SI), X0
	VINSERTI128 $1, 8(SI), Y0, Y0
	PAIRS_OF_COLUMNS(Y0, Y0, Y1, Y2, Y3)
	SUM(Y0, Y1, Y2, Y3, Y12, Y13, Y14, Y15, Y11)
	VEXTRACTI128 $1, Y0, X1
	VPACKUSWB X1, X0, X0
	STORE(VMOVDQU, X0, X1, store16)
	NEXT(loop16)

loop8:
	VMOVDQU (SI), X0
	PAIRS_OF_COLUMNS(X0, X0, X1, X2, X3)
	SUM(X0, X1, X2, X3, X12, X13, X14, X15, X11)
	VPACKUSWB X0, X0, X0
	STORE(VMOVQ, X0, X1, store8)
	NEXT(loop8)

loop4:
	VMOVDQU (SI), X0
	PAIRS_OF_COLUMNS(X0, X0, X1, X2, X3)
	SUM(X0, X1, X2, X3, X12, X13, X14, X15, X11)
	VPACKUSWB X0, X0, X0
	STORE(VMOVD, X0, X1, store4)
	NEXT(loop4)

// func filterColumnsAsm(dst, src *uint8, dstStride, srcStride, width, height int, f *tapPairs, mix bool)
TEXT ·filterColumnsAsm(SB), NOSPLIT, $0-57
	ARGUMENTS
	LEAQ (R9)(R9*2), R11
	LEAQ (SI)(R9*4), BX
	CMPQ R10, $32
	JLT  small

wide:
	PAIRS_OF_ROWS(Y0, Y1, Y2, Y3, Y4, Y5, Y6, Y7, Y8)
	SUM(Y0, Y1, Y2, Y3, Y12, Y13, Y14, Y15, Y11)
	SUM(Y4, Y5, Y6, Y7, Y12, Y13, Y14, Y15, Y11)
	VPACKUSWB Y4, Y0, Y0
	STORE(VMOVDQU, Y0, Y1, store32)
	NEXT(wide)

small:
	CMPQ R10, $8
	JLT  loop4
	JEQ  loop8

loop16:
	PAIRS_OF_ROWS(X0, X1, X2, X3, X4, X5, X6, X7, X8)
	SUM(X0, X1, X2, X3, X12, X13, X14, X15, X11)
	SUM(X4, X5, X6, X7, X12, X13, X14, X15, X11)
	VPACKUSWB X4, X0, X0
	STORE(VMOVDQU, X0, X1, store16)
	NEXT(loop16)

loop8:
	PAIRS_OF_SHORT_ROWS(X0, X1, X2, X3, X8)
	SUM(X0, X1, X2, X3, X12, X13, X14, X15, X11)
	VPACKUSWB X0, X0, X0
	STORE(VMOVQ, X0, X1, store8)
	NEXT(loop8)

loop4:
	PAIRS_OF_SHORT_ROWS(X0, X1, X2, X3, X8)
	SUM(X0, X1, X2, X3, X12, X13, X14, X15, X11)
	VPACKUSWB X0, X0, X0
	STORE(VMOVD, X0, X1, store4)
	NEXT(loop4)
