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

// STORE_SMALL writes X0 for the widths 16, 8 and 4.
#define STORE_SMALL(loop, mix16, width8, mix8, width4, mix4, end) \
	CMPQ R10, $8                \
	JEQ  width8                 \
	JLT  width4                 \
	TESTL DX, DX                \
	JEQ  mix16                  \
	VPAVGB (DI), X0, X0         \
mix16:                          \
	VMOVDQU X0, (DI)            \
	JMP  end                    \
width8:                         \
	TESTL DX, DX                \
	JEQ  mix8                   \
	VMOVQ (DI), X1              \
	VPAVGB X1, X0, X0           \
mix8:                           \
	VMOVQ X0, (DI)              \
	JMP  end                    \
width4:                         \
	TESTL DX, DX                \
	JEQ  mix4                   \
	VMOVD (DI), X1              \
	VPAVGB X1, X0, X0           \
mix4:                           \
	VMOVD X0, (DI)              \
end:                            \
	ADDQ R8, DI                 \
	DECQ CX                     \
	JNZ  loop                   \
	VZEROUPPER                  \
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
	TESTL DX, DX
	JEQ  store
	VPAVGB (DI), Y0, Y0
store:
	VMOVDQU Y0, (DI)
	ADDQ R9, SI
	ADDQ R8, DI
	DECQ CX
	JNZ  wide
	VZEROUPPER
	RET

small:
	VMOVDQU (SI), X0
	VMOVDQU 2(SI), X1
	VMOVDQU 4(SI), X2
	VMOVDQU 6(SI), X3
	SUM(X0, X1, X2, X3, X12, X13, X14, X15, X11)
	VMOVDQU 1(SI), X4
	VMOVDQU 3(SI), X5
	VMOVDQU 5(SI), X6
	VMOVDQU 7(SI), X7
	SUM(X4, X5, X6, X7, X12, X13, X14, X15, X11)
	VPACKUSWB X4, X0, X0
	VPSHUFB X10, X0, X0
	ADDQ R9, SI
	STORE_SMALL(small, mix16, width8, mix8, width4, mix4, end)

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
	TESTL DX, DX
	JEQ  store
	VPAVGB (DI), Y0, Y0
store:
	VMOVDQU Y0, (DI)
	ADDQ R9, SI
	ADDQ R9, BX
	ADDQ R8, DI
	DECQ CX
	JNZ  wide
	VZEROUPPER
	RET

small:
	PAIRS_OF_ROWS(X0, X1, X2, X3, X4, X5, X6, X7, X8)
	SUM(X0, X1, X2, X3, X12, X13, X14, X15, X11)
	SUM(X4, X5, X6, X7, X12, X13, X14, X15, X11)
	VPACKUSWB X4, X0, X0
	ADDQ R9, SI
	ADDQ R9, BX
	STORE_SMALL(small, mix16, width8, mix8, width4, mix4, end)
