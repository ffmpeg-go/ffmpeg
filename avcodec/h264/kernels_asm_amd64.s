// H.264 video decoder: assembly code for samples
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

// Ported from libavcodec/x86/h264_qpel.asm, h264_chromamc.asm, h264_idct.asm and h264_deblock.asm in FFmpeg 9.1.

//go:build ffasm && goexperiment.simd

#include "textflag.h"

// The positions of the pairs of adjacent samples for 8 columns. The second half of a vector starts 5 samples after the first
// one, and its first column is the ninth column of the block.
DATA pairs0<>+0(SB)/8, $0x0403030202010100
DATA pairs0<>+8(SB)/8, $0x0807070606050504
DATA pairs0<>+16(SB)/8, $0x0706060505040403
DATA pairs0<>+24(SB)/8, $0x0B0A0A0909080807
GLOBL pairs0<>(SB), RODATA|NOPTR, $32

DATA pairs1<>+0(SB)/8, $0x0605050404030302
DATA pairs1<>+8(SB)/8, $0x0A09090808070706
DATA pairs1<>+16(SB)/8, $0x0908080707060605
DATA pairs1<>+24(SB)/8, $0x0D0C0C0B0B0A0A09
GLOBL pairs1<>(SB), RODATA|NOPTR, $32

DATA pairs2<>+0(SB)/8, $0x0807070606050504
DATA pairs2<>+8(SB)/8, $0x0C0B0B0A0A090908
DATA pairs2<>+16(SB)/8, $0x0B0A0A0909080807
DATA pairs2<>+24(SB)/8, $0x0F0E0E0D0D0C0C0B
GLOBL pairs2<>(SB), RODATA|NOPTR, $32

// The bytes of four 32-bit strengths for 16 samples of luma, and for 8 samples of chroma.
DATA lumaStrengths<>+0(SB)/8, $0x0404040400000000
DATA lumaStrengths<>+8(SB)/8, $0x0C0C0C0C08080808
GLOBL lumaStrengths<>(SB), RODATA|NOPTR, $16

DATA chromaStrengths<>+0(SB)/8, $0x0C0C080804040000
DATA chromaStrengths<>+8(SB)/8, $0xFFFFFFFFFFFFFFFF
GLOBL chromaStrengths<>(SB), RODATA|NOPTR, $16

// The factors of the filter with six taps, for three pairs of samples.
DATA outer1<>+0(SB)/8, $0xFB01FB01FB01FB01
DATA outer1<>+8(SB)/8, $0xFB01FB01FB01FB01
DATA outer1<>+16(SB)/8, $0xFB01FB01FB01FB01
DATA outer1<>+24(SB)/8, $0xFB01FB01FB01FB01
GLOBL outer1<>(SB), RODATA|NOPTR, $32

DATA middle<>+0(SB)/8, $0x1414141414141414
DATA middle<>+8(SB)/8, $0x1414141414141414
DATA middle<>+16(SB)/8, $0x1414141414141414
DATA middle<>+24(SB)/8, $0x1414141414141414
GLOBL middle<>(SB), RODATA|NOPTR, $32

DATA outer2<>+0(SB)/8, $0x01FB01FB01FB01FB
DATA outer2<>+8(SB)/8, $0x01FB01FB01FB01FB
DATA outer2<>+16(SB)/8, $0x01FB01FB01FB01FB
DATA outer2<>+24(SB)/8, $0x01FB01FB01FB01FB
GLOBL outer2<>(SB), RODATA|NOPTR, $32

DATA words1024<>+0(SB)/8, $0x0400040004000400
DATA words1024<>+8(SB)/8, $0x0400040004000400
DATA words1024<>+16(SB)/8, $0x0400040004000400
DATA words1024<>+24(SB)/8, $0x0400040004000400
GLOBL words1024<>(SB), RODATA|NOPTR, $32

DATA words32<>+0(SB)/8, $0x0020002000200020
DATA words32<>+8(SB)/8, $0x0020002000200020
DATA words32<>+16(SB)/8, $0x0020002000200020
DATA words32<>+24(SB)/8, $0x0020002000200020
GLOBL words32<>(SB), RODATA|NOPTR, $32

DATA bytes1<>+0(SB)/8, $0x0101010101010101
DATA bytes1<>+8(SB)/8, $0x0101010101010101
GLOBL bytes1<>(SB), RODATA|NOPTR, $16

DATA bytes3<>+0(SB)/8, $0x0303030303030303
DATA bytes3<>+8(SB)/8, $0x0303030303030303
GLOBL bytes3<>(SB), RODATA|NOPTR, $16

DATA bytes161<>+0(SB)/8, $0xA1A1A1A1A1A1A1A1
DATA bytes161<>+8(SB)/8, $0xA1A1A1A1A1A1A1A1
GLOBL bytes161<>(SB), RODATA|NOPTR, $16

DATA first32<>+0(SB)/8, $0x0000000000000020
DATA first32<>+8(SB)/8, $0x0000000000000000
GLOBL first32<>(SB), RODATA|NOPTR, $16

// STORE writes one row of the output for a width: 16, 8, 4 or 2 samples.
#define STORE16(from, to) VMOVDQU from, to
#define STORE8(from, to) VMOVQ from, to
#define STORE4(from, to) VMOVD from, to
#define STORE2(from, to) VPEXTRW $0, from, to

// LOAD is the opposite.
#define LOAD16(from, to) VMOVDQU from, to
#define LOAD8(from, to) VMOVQ from, to
#define LOAD4(from, to) VMOVD from, to
#define LOAD2(from, to) MOVWLZX from, AX; VMOVD AX, to

// PARAMETERS reads the parameters of the functions for motion.
#define PARAMETERS \
	MOVQ dst+0(FP), DI \
	MOVQ src+8(FP), SI \
	MOVQ dstStride+16(FP), R8 \
	MOVQ srcStride+24(FP), R9 \
	MOVQ width+32(FP), R10 \
	MOVQ height+40(FP), CX

// SELECT goes to the loop for the width in R10.
#define SELECT(loop8, loop4, loop2) \
	CMPQ R10, $8 \
	JEQ  loop8 \
	CMPQ R10, $4 \
	JEQ  loop4 \
	JLT  loop2

// NEXT goes to the next row.
#define NEXT(loop) \
	ADDQ R9, SI \
	ADDQ R8, DI \
	DECQ CX \
	JNZ  loop \
	VZEROUPPER \
	RET

// FACTORS reads the factors of the filter.
#define FACTORS \
	VMOVDQU outer1<>(SB), Y13 \
	VMOVDQU middle<>(SB), Y14 \
	VMOVDQU outer2<>(SB), Y15

// TAP6 multiplies three vectors of pairs with the filter. The result is in the first one.
#define TAP6(a, b, c, f0, f1, f2) \
	VPMADDUBSW f0, a, a \
	VPMADDUBSW f1, b, b \
	VPMADDUBSW f2, c, c \
	VPADDW     b, a, a \
	VPADDW     c, a, a

// PAIRS makes the pairs of adjacent samples of a row.
#define PAIRS(from, a, b, c) \
	VPSHUFB pairs1<>(SB), from, b \
	VPSHUFB pairs2<>(SB), from, c \
	VPSHUFB pairs0<>(SB), from, a

// ROW16 and ROW8 apply the filter to one row. The results are the 16-bit values in a.
#define ROW16(address, a, b, c) \
	VMOVDQU     (address), X6 \
	VINSERTI128 $1, 5(address), Y6, Y6 \
	PAIRS(Y6, a, b, c) \
	TAP6(a, b, c, Y13, Y14, Y15)
#define ROW8(address, a, b, c) \
	VMOVDQU (address), X6 \
	PAIRS(X6, a, b, c) \
	TAP6(a, b, c, X13, X14, X15)

// HORIZONTAL is the loop of horizontalAsm for up to 8 columns.
#define HORIZONTAL(loop, store) \
loop: \
	ROW8(SI, X0, X1, X2) \
	VPMULHRSW X12, X0, X0 \
	VPACKUSWB X0, X0, X0 \
	store(X0, (DI)) \
	NEXT(loop)

// PAIR16 and PAIR8 join a row in X6 with the next row. Then X6 has the next row.
#define PAIR16(to, small) \
	VMOVDQU    (SI), small \
	ADDQ       R9, SI \
	VPERMQ     $0x10, to, to \
	VPUNPCKLBW to, Y6, Y7 \
	VMOVDQA    to, Y6 \
	VMOVDQA    Y7, to
#define PAIR8(to, small) \
	VMOVQ      (SI), small \
	ADDQ       R9, SI \
	VPUNPCKLBW small, X6, X7 \
	VMOVDQA    small, X6 \
	VMOVDQA    X7, small

// VERTICALSTART reads the first rows of verticalAsm.
#define VERTICALSTART(pair) \
	ADDQ R9, SI \
	pair(Y0, X0) \
	pair(Y1, X1) \
	pair(Y2, X2) \
	pair(Y3, X3)

// VERTICAL calculates one row. Y0 to Y4 have the pairs of adjacent rows.
#define VERTICAL(pair, a, b, c, f0, f1, f2) \
	pair(Y4, X4) \
	VPMADDUBSW f0, a, a \
	VPMADDUBSW f1, b, Y5 \
	VPMADDUBSW f2, c, Y7 \
	VPADDW     Y5, Y0, Y0 \
	VPADDW     Y7, Y0, Y5 \
	VMOVDQA    Y1, Y0 \
	VMOVDQA    Y2, Y1 \
	VMOVDQA    Y3, Y2 \
	VMOVDQA    Y4, Y3 \
	VPMULHRSW  Y12, Y5, Y5

// VERTICAL8 is the loop of verticalAsm for up to 8 columns.
#define VERTICAL8(loop, store) \
loop: \
	VERTICAL(PAIR8, Y0, Y2, Y4, Y13, Y14, Y15) \
	VPACKUSWB X5, X5, X5 \
	store(X5, (DI)) \
	ADDQ R8, DI \
	DECQ CX \
	JNZ  loop \
	VZEROUPPER \
	RET

// BOTH calculates one row from the 16-bit values of six rows in Y0 to Y5. The sum of the products needs more than 16 bits.
// This order of additions and shifts gives the same result with 16 bits.
#define BOTH \
	VPADDW  Y5, Y0, Y7 \
	VPADDW  Y4, Y1, Y8 \
	VPADDW  Y3, Y2, Y9 \
	VPSUBW  Y8, Y7, Y7 \
	VPSRAW  $2, Y7, Y7 \
	VPSUBSW Y8, Y7, Y7 \
	VPADDSW Y9, Y7, Y7 \
	VPSRAW  $2, Y7, Y7 \
	VPADDW  Y9, Y7, Y7 \
	VPADDW  Y12, Y7, Y7 \
	VPSRAW  $6, Y7, Y7 \
	VMOVDQA Y1, Y0 \
	VMOVDQA Y2, Y1 \
	VMOVDQA Y3, Y2 \
	VMOVDQA Y4, Y3 \
	VMOVDQA Y5, Y4

// FIRSTROWS calculates the first five rows of bothAsm.
#define FIRSTROWS(row, a, b, c, d, e, t, u) \
	row(SI, a, t, u) \
	ADDQ R9, SI \
	row(SI, b, t, u) \
	ADDQ R9, SI \
	row(SI, c, t, u) \
	ADDQ R9, SI \
	row(SI, d, t, u) \
	ADDQ R9, SI \
	row(SI, e, t, u) \
	ADDQ R9, SI

// BOTH8 is the loop of bothAsm for up to 8 columns.
#define BOTH8(loop, store) \
loop: \
	ROW8(SI, X5, X10, X11) \
	BOTH \
	VPACKUSWB X7, X7, X7 \
	store(X7, (DI)) \
	NEXT(loop)

// COPY and MEAN are the loops of copyAsm and meanAsm.
#define COPY(loop, load, store) \
loop: \
	load((SI), X0) \
	store(X0, (DI)) \
	NEXT(loop)
#define MEAN(loop, load, store) \
loop: \
	load((SI), X0) \
	load((DI), X1) \
	VPAVGB X1, X0, X0 \
	store(X0, (DI)) \
	NEXT(loop)

// CHROMAROW calculates the horizontal mean of a row.
#define CHROMAROW(to, t) \
	VMOVQ      (SI), to \
	VMOVQ      1(SI), t \
	VPUNPCKLBW t, to, to \
	VPMADDUBSW X8, to, to

// CHROMA is the loop of chromaAsm.
#define CHROMA(loop, store) \
loop: \
	CHROMAROW(X1, X2) \
	VPMULLW   X10, X0, X0 \
	VPMULLW   X11, X1, X2 \
	VPADDW    X2, X0, X0 \
	VPADDW    X12, X0, X0 \
	VPSRLW    $6, X0, X0 \
	VPACKUSWB X0, X0, X0 \
	store(X0, (DI)) \
	VMOVDQA   X1, X0 \
	NEXT(loop)

// TRANSFORM8 applies the inverse transform to the columns of X0 to X7. The results are in X12, X14, X2, X4, X9, X6, X15 and X13.
#define TRANSFORM8 \
	VPADDW X4, X0, X8 \
	VPSUBW X4, X0, X0 \
	VPSRAW $1, X2, X9 \
	VPSUBW X6, X9, X9 \
	VPSRAW $1, X6, X6 \
	VPADDW X2, X6, X6 \
	VPADDW X6, X8, X10 \
	VPSUBW X6, X8, X8 \
	VPADDW X9, X0, X11 \
	VPSUBW X9, X0, X0 \
	VPSUBW X3, X5, X2 \
	VPSUBW X7, X2, X2 \
	VPSRAW $1, X7, X4 \
	VPSUBW X4, X2, X2 \
	VPADDW X7, X1, X4 \
	VPSUBW X3, X4, X4 \
	VPSRAW $1, X3, X6 \
	VPSUBW X6, X4, X4 \
	VPSUBW X1, X7, X6 \
	VPADDW X5, X6, X6 \
	VPSRAW $1, X5, X9 \
	VPADDW X9, X6, X6 \
	VPADDW X5, X3, X9 \
	VPADDW X1, X9, X9 \
	VPSRAW $1, X1, X1 \
	VPADDW X1, X9, X9 \
	VPSRAW $2, X9, X1 \
	VPADDW X2, X1, X1 \
	VPSRAW $2, X6, X3 \
	VPADDW X4, X3, X3 \
	VPSRAW $2, X4, X5 \
	VPSUBW X6, X5, X5 \
	VPSRAW $2, X2, X7 \
	VPSUBW X7, X9, X7 \
	VPADDW X7, X10, X12 \
	VPSUBW X7, X10, X13 \
	VPADDW X5, X11, X14 \
	VPSUBW X5, X11, X15 \
	VPADDW X3, X0, X2 \
	VPSUBW X3, X0, X6 \
	VPADDW X1, X8, X4 \
	VPSUBW X1, X8, X9

// TRANSPOSE8 exchanges the rows and the columns of the results of TRANSFORM8. The output is in X0 to X7.
#define TRANSPOSE8 \
	VPUNPCKLWD  X14, X12, X0 \
	VPUNPCKHWD  X14, X12, X1 \
	VPUNPCKLWD  X4, X2, X3 \
	VPUNPCKHWD  X4, X2, X5 \
	VPUNPCKLWD  X6, X9, X7 \
	VPUNPCKHWD  X6, X9, X8 \
	VPUNPCKLWD  X13, X15, X10 \
	VPUNPCKHWD  X13, X15, X11 \
	VPUNPCKLDQ  X3, X0, X12 \
	VPUNPCKHDQ  X3, X0, X13 \
	VPUNPCKLDQ  X5, X1, X14 \
	VPUNPCKHDQ  X5, X1, X15 \
	VPUNPCKLDQ  X10, X7, X2 \
	VPUNPCKHDQ  X10, X7, X4 \
	VPUNPCKLDQ  X11, X8, X6 \
	VPUNPCKHDQ  X11, X8, X9 \
	VPUNPCKLQDQ X2, X12, X0 \
	VPUNPCKHQDQ X2, X12, X1 \
	VPUNPCKLQDQ X4, X13, X2 \
	VPUNPCKHQDQ X4, X13, X3 \
	VPUNPCKLQDQ X6, X14, X4 \
	VPUNPCKHQDQ X6, X14, X5 \
	VPUNPCKLQDQ X9, X15, X6 \
	VPUNPCKHQDQ X9, X15, X7

// ADDROW8 adds a result to 8 samples.
#define ADDROW8(from, address) \
	VPSRAW    $6, from, from \
	VPMOVZXBW address, X0 \
	VPADDW    from, X0, X0 \
	VPACKUSWB X0, X0, X0 \
	VMOVQ     X0, address

// TRANSFORM4 applies the inverse transform to the columns of X0 to X3. It changes X4 to X7.
#define TRANSFORM4 \
	VPADDW X2, X0, X4 \
	VPSUBW X2, X0, X5 \
	VPSRAW $1, X1, X6 \
	VPSUBW X3, X6, X6 \
	VPSRAW $1, X3, X7 \
	VPADDW X1, X7, X7 \
	VPADDW X7, X4, X0 \
	VPADDW X6, X5, X1 \
	VPSUBW X6, X5, X2 \
	VPSUBW X7, X4, X3

// ADDROWS4 adds the results in the two halves of a vector to two rows with 4 samples.
#define ADDROWS4(from, first, second) \
	VPSRAW    $6, from, from \
	VMOVD     first, X4 \
	VPINSRD   $1, second, X4, X4 \
	VPMOVZXBW X4, X4 \
	VPADDW    from, X4, X4 \
	VPACKUSWB X4, X4, X4 \
	VMOVD     X4, first \
	VPEXTRD   $1, X4, second

// ADDMEAN is the loop of addMeanAsm.
#define ADDMEAN(loop, load, store) \
loop: \
	load((DI), X0) \
	VPADDUSB X1, X0, X0 \
	VPSUBUSB X2, X0, X0 \
	store(X0, (DI)) \
	ADDQ DX, DI \
	DECQ CX \
	JNZ  loop \
	VZEROUPPER \
	RET

// DIFFERENCE calculates the absolute differences of a and b.
#define DIFFERENCE(a, b, t, to) \
	VPSUBUSB b, a, to \
	VPSUBUSB a, b, t \
	VPOR     t, to, to

// FILTERMASK calculates the mask of the samples to filter in X8. X1 to X4 are the samples p1, p0, q0 and q1. X7 gets beta-1.
#define FILTERMASK \
	MOVL (SI), AX \
	DECL AX \
	VMOVD AX, X6 \
	VPBROADCASTB X6, X6 \
	MOVL 4(SI), AX \
	DECL AX \
	VMOVD AX, X7 \
	VPBROADCASTB X7, X7 \
	DIFFERENCE(X2, X3, X9, X8) \
	VPSUBUSB X6, X8, X8 \
	DIFFERENCE(X1, X2, X9, X10) \
	VPSUBUSB X7, X10, X10 \
	VPOR     X10, X8, X8 \
	DIFFERENCE(X4, X3, X9, X10) \
	VPSUBUSB X7, X10, X10 \
	VPOR     X10, X8, X8 \
	VPXOR    X15, X15, X15 \
	VPCMPEQB X15, X8, X8

// FILTERMIDDLE changes p0 in X2 and q0 in X3. X14 has the largest changes.
#define FILTERMIDDLE \
	VPCMPEQB X13, X13, X13 \
	VPXOR    X2, X3, X9 \
	VPAND    bytes1<>(SB), X9, X9 \
	VPXOR    X13, X4, X10 \
	VPAVGB   X1, X10, X10 \
	VPAVGB   bytes3<>(SB), X10, X10 \
	VPXOR    X13, X2, X11 \
	VPAVGB   X3, X11, X11 \
	VPAVGB   X9, X10, X10 \
	VPADDUSB X11, X10, X10 \
	VMOVDQU  bytes161<>(SB), X12 \
	VPSUBUSB X10, X12, X11 \
	VPSUBUSB X12, X10, X10 \
	VPMINUB  X14, X11, X11 \
	VPMINUB  X14, X10, X10 \
	VPSUBUSB X11, X2, X2 \
	VPSUBUSB X10, X3, X3 \
	VPADDUSB X10, X2, X2 \
	VPADDUSB X11, X3, X3

// FILTEROUTER calculates a new value for p1 or q1. X14 is the limit of the change, and near is the mask of its positions. outer
// is p2 or q2.
#define FILTEROUTER(sample, outer, near, to) \
	VPAVGB   X3, X2, X10 \
	VPXOR    X10, outer, X11 \
	VPAVGB   outer, X10, X10 \
	VPAND    bytes1<>(SB), X11, X11 \
	VPSUBB   X11, X10, X10 \
	VPAND    near, X14, X12 \
	VPSUBUSB X12, sample, X11 \
	VPADDUSB X12, sample, X12 \
	VPMAXUB  X11, X10, X10 \
	VPMINUB  X12, X10, to

// READROWS reads 8 samples of row i and of row i+8. AX and BX are the addresses of the rows.
#define READROWS(a, b, to, small) \
	VMOVQ       a, small \
	VMOVQ       b, X15 \
	VINSERTI128 $1, X15, to, to

// WRITEROWS writes 4 rows with 4 samples.
#define WRITEROWS(from, address) \
	VMOVD   from, (address) \
	VPEXTRD $1, from, (address)(DX*1) \
	VPEXTRD $2, from, (address)(DX*2) \
	VPEXTRD $3, from, (address)(R9*1)

// filterLumaAsm filters 16 positions of an edge. X0 to X5 are the samples p2, p1, p0, q0, q1 and q2. SI is the address of the
// thresholds. X1 to X4 get the new values.
TEXT filterLumaAsm<>(SB), NOSPLIT, $0-0
	FILTERMASK
	VMOVDQU  8(SI), X14
	VPSHUFB  lumaStrengths<>(SB), X14, X14
	VPCMPGTB X14, X15, X9
	VPANDN   X8, X9, X8  // The filter ignores negative strengths.
	VPAND    X8, X14, X14

	// X6 and X7 show where the filter also changes p1 and q1.
	DIFFERENCE(X0, X2, X9, X6)
	VPSUBUSB X7, X6, X6
	DIFFERENCE(X5, X3, X9, X10)
	VPSUBUSB X7, X10, X7
	VPCMPEQB X15, X6, X6
	VPCMPEQB X15, X7, X7
	VPAND    X8, X6, X6
	VPAND    X8, X7, X7
	FILTEROUTER(X1, X0, X6, X8)
	FILTEROUTER(X4, X5, X7, X5)
	VPSUBB   X6, X14, X14
	VPSUBB   X7, X14, X14
	FILTERMIDDLE
	VMOVDQA  X8, X1
	VMOVDQA  X5, X4
	RET

// filterChromaAsm is filterLumaAsm for 8 positions of an edge of chroma. It uses only X1 to X4 and changes only X2 and X3.
TEXT filterChromaAsm<>(SB), NOSPLIT, $0-0
	FILTERMASK
	VMOVDQU  8(SI), X14
	VPSHUFB  chromaStrengths<>(SB), X14, X14
	VPCMPEQB X13, X13, X13
	VPSUBB   X13, X14, X14 // The limit is the strength plus one.
	VPAND    X8, X14, X14
	FILTERMIDDLE
	RET

// func lumaBetweenRows(pix *uint8, stride int, l *limits)
TEXT ·lumaBetweenRows(SB), NOSPLIT, $0-24
	MOVQ pix+0(FP), DI
	MOVQ stride+8(FP), DX
	MOVQ l+16(FP), SI
	LEAQ (DX)(DX*2), AX
	MOVQ DI, BX
	SUBQ AX, BX
	VMOVDQU (BX), X0
	VMOVDQU (BX)(DX*1), X1
	VMOVDQU (BX)(DX*2), X2
	VMOVDQU (DI), X3
	VMOVDQU (DI)(DX*1), X4
	VMOVDQU (DI)(DX*2), X5
	CALL filterLumaAsm<>(SB)
	VMOVDQU X1, (BX)(DX*1)
	VMOVDQU X2, (BX)(DX*2)
	VMOVDQU X3, (DI)
	VMOVDQU X4, (DI)(DX*1)
	RET

// func chromaBetweenRows(pix *uint8, stride int, l *limits)
TEXT ·chromaBetweenRows(SB), NOSPLIT, $0-24
	MOVQ pix+0(FP), DI
	MOVQ stride+8(FP), DX
	MOVQ l+16(FP), SI
	MOVQ DI, BX
	SUBQ DX, BX
	SUBQ DX, BX
	VMOVQ (BX), X1
	VMOVQ (BX)(DX*1), X2
	VMOVQ (DI), X3
	VMOVQ (DI)(DX*1), X4
	CALL filterChromaAsm<>(SB)
	VMOVQ X2, (BX)(DX*1)
	VMOVQ X3, (DI)
	RET

// func lumaBetweenColumns(pix *uint8, stride int, l *limits)
TEXT ·lumaBetweenColumns(SB), NOSPLIT, $0-24
	MOVQ pix+0(FP), DI
	MOVQ stride+8(FP), DX
	MOVQ l+16(FP), SI
	SUBQ $4, DI
	LEAQ (DX)(DX*2), R9
	LEAQ (DI)(DX*4), R10
	LEAQ (DI)(DX*8), R11
	LEAQ (R10)(DX*8), R12
	READROWS((DI), (R11), Y0, X0)
	READROWS((DI)(DX*1), (R11)(DX*1), Y1, X1)
	READROWS((DI)(DX*2), (R11)(DX*2), Y2, X2)
	READROWS((DI)(R9*1), (R11)(R9*1), Y3, X3)
	READROWS((R10), (R12), Y4, X4)
	READROWS((R10)(DX*1), (R12)(DX*1), Y5, X5)
	READROWS((R10)(DX*2), (R12)(DX*2), Y6, X6)
	READROWS((R10)(R9*1), (R12)(R9*1), Y7, X7)
	VPUNPCKLBW Y1, Y0, Y0
	VPUNPCKLBW Y3, Y2, Y2
	VPUNPCKLBW Y5, Y4, Y4
	VPUNPCKLBW Y7, Y6, Y6
	VPUNPCKHWD Y2, Y0, Y1
	VPUNPCKLWD Y2, Y0, Y0
	VPUNPCKHWD Y6, Y4, Y5
	VPUNPCKLWD Y6, Y4, Y4
	VPUNPCKHDQ Y4, Y0, Y2 // Columns 2 and 3.
	VPUNPCKLDQ Y4, Y0, Y0 // Columns 0 and 1.
	VPUNPCKHDQ Y5, Y1, Y3 // Columns 6 and 7.
	VPUNPCKLDQ Y5, Y1, Y1 // Columns 4 and 5.
	VPERMQ $0xD8, Y0, Y0
	VPERMQ $0xD8, Y2, Y2
	VPERMQ $0xD8, Y1, Y4
	VPERMQ $0xD8, Y3, Y5
	VMOVDQA X4, X3
	VEXTRACTI128 $1, Y0, X0
	VMOVDQA X2, X1
	VEXTRACTI128 $1, Y2, X2
	VEXTRACTI128 $1, Y4, X4
	// Now X0 is column 1, X1 and X2 are the columns 2 and 3, X3 and X4 are the columns 4 and 5, and X5 is column 6.
	CALL filterLumaAsm<>(SB)
	ADDQ $2, DI
	ADDQ $2, R10
	ADDQ $2, R11
	ADDQ $2, R12
	VPUNPCKHBW X2, X1, X6
	VPUNPCKLBW X2, X1, X1
	VPUNPCKHBW X4, X3, X7
	VPUNPCKLBW X4, X3, X3
	VPUNPCKLWD X3, X1, X0
	VPUNPCKHWD X3, X1, X2
	VPUNPCKLWD X7, X6, X4
	VPUNPCKHWD X7, X6, X5
	WRITEROWS(X0, DI)
	WRITEROWS(X2, R10)
	WRITEROWS(X4, R11)
	WRITEROWS(X5, R12)
	VZEROUPPER
	RET

// func chromaBetweenColumns(pix *uint8, stride int, l *limits)
TEXT ·chromaBetweenColumns(SB), NOSPLIT, $0-24
	MOVQ pix+0(FP), DI
	MOVQ stride+8(FP), DX
	MOVQ l+16(FP), SI
	SUBQ $2, DI
	LEAQ (DX)(DX*2), R9
	LEAQ (DI)(DX*4), R10
	VMOVD   (DI), X0
	VPINSRD $1, (R10), X0, X0
	VMOVD   (DI)(DX*1), X1
	VPINSRD $1, (R10)(DX*1), X1, X1
	VMOVD   (DI)(DX*2), X2
	VPINSRD $1, (R10)(DX*2), X2, X2
	VMOVD   (DI)(R9*1), X3
	VPINSRD $1, (R10)(R9*1), X3, X3
	VPUNPCKLBW X1, X0, X0  // Rows 0 and 1, then rows 4 and 5.
	VPUNPCKLBW X3, X2, X2  // Rows 2 and 3, then rows 6 and 7.
	VPUNPCKLWD X2, X0, X1  // Rows 0 to 3.
	VPUNPCKHWD X2, X0, X3  // Rows 4 to 7.
	VPUNPCKLDQ X3, X1, X0  // Columns 0 and 1.
	VPUNPCKHDQ X3, X1, X4  // Columns 2 and 3.
	VMOVDQA    X0, X1
	VPSRLDQ    $8, X0, X2
	VMOVDQA    X4, X3
	VPSRLDQ    $8, X4, X4
	CALL filterChromaAsm<>(SB)
	VPUNPCKLBW X3, X2, X2
	VPEXTRW $0, X2, 1(DI)
	VPEXTRW $1, X2, 1(DI)(DX*1)
	VPEXTRW $2, X2, 1(DI)(DX*2)
	VPEXTRW $3, X2, 1(DI)(R9*1)
	VPEXTRW $4, X2, 1(R10)
	VPEXTRW $5, X2, 1(R10)(DX*1)
	VPEXTRW $6, X2, 1(R10)(DX*2)
	VPEXTRW $7, X2, 1(R10)(R9*1)
	RET

// func horizontalAsm(dst, src *uint8, dstStride, srcStride, width, height int)
TEXT ·horizontalAsm(SB), NOSPLIT, $0-48
	PARAMETERS
	FACTORS
	VMOVDQU words1024<>(SB), Y12
	SELECT(loop8, loop4, loop2)

loop16:
	ROW16(SI, Y0, Y1, Y2)
	VPMULHRSW Y12, Y0, Y0
	VEXTRACTI128 $1, Y0, X1
	VPACKUSWB X1, X0, X0
	VMOVDQU X0, (DI)
	NEXT(loop16)
	HORIZONTAL(loop8, STORE8)
	HORIZONTAL(loop4, STORE4)
	HORIZONTAL(loop2, STORE2)

// func verticalAsm(dst, src *uint8, dstStride, srcStride, width, height int)
TEXT ·verticalAsm(SB), NOSPLIT, $0-48
	PARAMETERS
	FACTORS
	VMOVDQU words1024<>(SB), Y12
	CMPQ R10, $16
	JLT  small
	VMOVDQU (SI), X6
	VPERMQ  $0x10, Y6, Y6
	VERTICALSTART(PAIR16)

loop16:
	VERTICAL(PAIR16, Y0, Y2, Y4, Y13, Y14, Y15)
	VEXTRACTI128 $1, Y5, X7
	VPACKUSWB X7, X5, X5
	VMOVDQU X5, (DI)
	ADDQ R8, DI
	DECQ CX
	JNZ  loop16
	VZEROUPPER
	RET

small:
	VMOVQ (SI), X6
	VERTICALSTART(PAIR8)
	SELECT(loop8, loop4, loop2)
	VERTICAL8(loop8, STORE8)
	VERTICAL8(loop4, STORE4)
	VERTICAL8(loop2, STORE2)

// func bothAsm(dst, src *uint8, dstStride, srcStride, width, height int)
TEXT ·bothAsm(SB), NOSPLIT, $0-48
	PARAMETERS
	FACTORS
	VMOVDQU words32<>(SB), Y12
	CMPQ R10, $16
	JLT  small
	FIRSTROWS(ROW16, Y0, Y1, Y2, Y3, Y4, Y10, Y11)

loop16:
	ROW16(SI, Y5, Y10, Y11)
	BOTH
	VEXTRACTI128 $1, Y7, X8
	VPACKUSWB X8, X7, X7
	VMOVDQU X7, (DI)
	NEXT(loop16)

small:
	FIRSTROWS(ROW8, X0, X1, X2, X3, X4, X10, X11)
	SELECT(loop8, loop4, loop2)
	BOTH8(loop8, STORE8)
	BOTH8(loop4, STORE4)
	BOTH8(loop2, STORE2)

// func copyAsm(dst, src *uint8, dstStride, srcStride, width, height int)
TEXT ·copyAsm(SB), NOSPLIT, $0-48
	PARAMETERS
	SELECT(loop8, loop4, loop2)
	COPY(loop16, LOAD16, STORE16)
	COPY(loop8, LOAD8, STORE8)
	COPY(loop4, LOAD4, STORE4)
	COPY(loop2, LOAD2, STORE2)

// func meanAsm(dst, src *uint8, dstStride, srcStride, width, height int)
TEXT ·meanAsm(SB), NOSPLIT, $0-48
	PARAMETERS
	SELECT(loop8, loop4, loop2)
	MEAN(loop16, LOAD16, STORE16)
	MEAN(loop8, LOAD8, STORE8)
	MEAN(loop4, LOAD4, STORE4)
	MEAN(loop2, LOAD2, STORE2)

// func chromaAsm(dst, src *uint8, dstStride, srcStride, width, height, x, y int)
TEXT ·chromaAsm(SB), NOSPLIT, $0-64
	PARAMETERS
	// The factors of two adjacent samples, and the factors of two rows.
	MOVQ x+48(FP), AX
	MOVL $8, DX
	SUBL AX, DX
	SHLL $8, AX
	ORL  DX, AX
	VMOVD AX, X8
	VPBROADCASTW X8, X8
	MOVQ y+56(FP), AX
	MOVL $8, DX
	SUBL AX, DX
	VMOVD DX, X10
	VPBROADCASTW X10, X10
	VMOVD AX, X11
	VPBROADCASTW X11, X11
	VMOVDQU words32<>(SB), X12
	CHROMAROW(X0, X2)
	ADDQ R9, SI
	SELECT(loop8, loop4, loop2)
	CHROMA(loop8, STORE8)
	CHROMA(loop4, STORE4)
	CHROMA(loop2, STORE2)

// func addTransform8Asm(pix *uint8, stride int, block *[64]int32)
TEXT ·addTransform8Asm(SB), NOSPLIT, $0-24
	MOVQ pix+0(FP), DI
	MOVQ stride+8(FP), DX
	MOVQ block+16(FP), SI
	VMOVDQU 0(SI), X0
	VPACKSSDW 16(SI), X0, X0
	VMOVDQU 32(SI), X1
	VPACKSSDW 48(SI), X1, X1
	VMOVDQU 64(SI), X2
	VPACKSSDW 80(SI), X2, X2
	VMOVDQU 96(SI), X3
	VPACKSSDW 112(SI), X3, X3
	VMOVDQU 128(SI), X4
	VPACKSSDW 144(SI), X4, X4
	VMOVDQU 160(SI), X5
	VPACKSSDW 176(SI), X5, X5
	VMOVDQU 192(SI), X6
	VPACKSSDW 208(SI), X6, X6
	VMOVDQU 224(SI), X7
	VPACKSSDW 240(SI), X7, X7
	VPADDW first32<>(SB), X0, X0 // This rounds all results.
	TRANSFORM8
	TRANSPOSE8
	TRANSFORM8
	LEAQ (DX)(DX*2), R9
	LEAQ (DI)(DX*4), BX
	ADDROW8(X12, (DI))
	ADDROW8(X14, (DI)(DX*1))
	ADDROW8(X2, (DI)(DX*2))
	ADDROW8(X4, (DI)(R9*1))
	ADDROW8(X9, (BX))
	ADDROW8(X6, (BX)(DX*1))
	ADDROW8(X15, (BX)(DX*2))
	ADDROW8(X13, (BX)(R9*1))
	VPXOR X0, X0, X0
	VMOVDQU Y0, 0(SI)
	VMOVDQU Y0, 32(SI)
	VMOVDQU Y0, 64(SI)
	VMOVDQU Y0, 96(SI)
	VMOVDQU Y0, 128(SI)
	VMOVDQU Y0, 160(SI)
	VMOVDQU Y0, 192(SI)
	VMOVDQU Y0, 224(SI)
	VZEROUPPER
	RET

// func addTransform4Asm(pix *uint8, stride int, block *[16]int32)
TEXT ·addTransform4Asm(SB), NOSPLIT, $0-24
	MOVQ pix+0(FP), DI
	MOVQ stride+8(FP), DX
	MOVQ block+16(FP), SI
	VMOVDQU (SI), X0
	VPACKSSDW 16(SI), X0, X0
	VMOVDQU 32(SI), X2
	VPACKSSDW 48(SI), X2, X2
	VPADDW first32<>(SB), X0, X0
	VPSRLDQ $8, X0, X1
	VPSRLDQ $8, X2, X3
	TRANSFORM4
	VPUNPCKLWD X1, X0, X0
	VPUNPCKLWD X3, X2, X2
	VPUNPCKHDQ X2, X0, X4
	VPUNPCKLDQ X2, X0, X0
	VPSRLDQ $8, X0, X1
	VMOVDQA X4, X2
	VPSRLDQ $8, X4, X3
	TRANSFORM4
	VPUNPCKLQDQ X1, X0, X0
	VPUNPCKLQDQ X3, X2, X2
	LEAQ (DI)(DX*2), BX
	ADDROWS4(X0, (DI), (DI)(DX*1))
	ADDROWS4(X2, (BX), (BX)(DX*1))
	VPXOR X0, X0, X0
	VMOVDQU Y0, (SI)
	VMOVDQU Y0, 32(SI)
	VZEROUPPER
	RET

// func addMeanAsm(pix *uint8, stride, n int, more, less uint8)
TEXT ·addMeanAsm(SB), NOSPLIT, $0-26
	MOVQ pix+0(FP), DI
	MOVQ stride+8(FP), DX
	MOVQ n+16(FP), CX
	VPBROADCASTB more+24(FP), X1
	VPBROADCASTB less+25(FP), X2
	CMPQ CX, $8
	JEQ  loop8
	ADDMEAN(loop4, LOAD4, STORE4)
	ADDMEAN(loop8, LOAD8, STORE8)
