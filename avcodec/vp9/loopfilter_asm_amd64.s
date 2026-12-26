// VP9 video decoder: assembly code for the loop filter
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

// Ported from libavcodec/x86/vp9lpf.asm in FFmpeg 9.1.

//go:build ffasm && goexperiment.simd

#include "textflag.h"

// SPLAT makes a constant of 32 equal bytes.
#define SPLAT(name, value) \
	DATA name<>+0(SB)/8, value  \
	DATA name<>+8(SB)/8, value  \
	DATA name<>+16(SB)/8, value \
	DATA name<>+24(SB)/8, value \
	GLOBL name<>(SB), RODATA|NOPTR, $32

SPLAT(bytes1, $0x0101010101010101)
SPLAT(bytes3, $0x0303030303030303)
SPLAT(bytes4, $0x0404040404040404)
SPLAT(bytes16, $0x1010101010101010)
SPLAT(bytes31, $0x1F1F1F1F1F1F1F1F)
SPLAT(bytes127, $0x7F7F7F7F7F7F7F7F)
SPLAT(bytes128, $0x8080808080808080)
SPLAT(words4, $0x0004000400040004)
SPLAT(words8, $0x0008000800080008)

// The positions of the bytes that join the two halves of each part of a vector.
DATA joinHalves8<>+0(SB)/8, $0x0B030A0209010800
DATA joinHalves8<>+8(SB)/8, $0x0F070E060D050C04
DATA joinHalves8<>+16(SB)/8, $0x0B030A0209010800
DATA joinHalves8<>+24(SB)/8, $0x0F070E060D050C04
GLOBL joinHalves8<>(SB), RODATA|NOPTR, $32

// The 16 lines of samples that are parallel to the edge. The edge is between LINE7 and LINE8.
#define LINE0 (AX)
#define LINE1 (AX)(DX*1)
#define LINE2 (AX)(DX*2)
#define LINE3 (AX)(R9*1)
#define LINE4 (BX)
#define LINE5 (BX)(DX*1)
#define LINE6 (BX)(DX*2)
#define LINE7 (BX)(R9*1)
#define LINE8 (DI)
#define LINE9 (DI)(DX*1)
#define LINE10 (DI)(DX*2)
#define LINE11 (DI)(R9*1)
#define LINE12 (CX)
#define LINE13 (CX)(DX*1)
#define LINE14 (CX)(DX*2)
#define LINE15 (CX)(R9*1)

// The positions of the parts of edgeLimits.
#define EDGE 0
#define INSIDE 16
#define HIGH 32
#define WIDTH4 48
#define WIDTH8 64
#define WIDTH16 80

// LIMIT reads one part of edgeLimits. The Go code writes it as two halves, and a read of the two halves at a time is slow.
#define LIMIT(offset, to) \
	VMOVQ   offset(SI), to         \
	VPINSRQ $1, offset+8(SI), to, to

// DIFFERENCE calculates the absolute differences of a and b.
#define DIFFERENCE(a, b, t, to) \
	VPSUBUSB b, a, to \
	VPSUBUSB a, b, t  \
	VPOR     t, to, to

// MORE changes most to the maximum of itself and the absolute differences of a and b.
#define MORE(a, b, t, u, most) \
	DIFFERENCE(a, b, t, u) \
	VPMAXUB u, most, most

// BLEND writes the 16 words of Y9 as bytes to a line, but only where the mask is 1. It changes X10 and X11.
#define BLEND(mask, line) \
	VEXTRACTI128 $1, Y9, X10       \
	VPACKUSWB X10, X9, X9          \
	VMOVDQU   line, X11            \
	VPBLENDVB mask, X9, X11, X11   \
	VMOVDQU   X11, line

// SMOOTH4 writes the mean value of 8 samples to a line. Y8 has the sum without the sample in the middle.
#define SMOOTH4(middle, line) \
	VPADDW middle, Y8, Y9 \
	VPSRLW $3, Y9, Y9     \
	BLEND(X12, line)

// SMOOTH8 is SMOOTH4 for 16 samples. It reads the sample in the middle from the line.
#define SMOOTH8(line) \
	VPMOVZXBW line, Y9    \
	VPADDW    Y9, Y8, Y9  \
	VPSRLW    $4, Y9, Y9  \
	BLEND(X13, line)

// SLIDE moves the sum in Y8 by one sample.
#define SLIDE(add, remove) \
	VPADDW add, Y8, Y8    \
	VPSUBW remove, Y8, Y8

// SLIDELINE is SLIDE with a sample from a line.
#define SLIDELINE(line, remove) \
	VPMOVZXBW line, Y9 \
	SLIDE(Y9, remove)

// READCOLUMNS changes 16 rows with 8 samples to 8 lines in the buffer. R10 is the address of the first row, R9 is three times
// the stride.
#define READCOLUMNS(line) \
	LEAQ (R10)(DX*8), BX        \
	MOVQ R10, AX                \
	VMOVDQU (AX), X0            \
	VINSERTI128 $1, (BX), Y0, Y0 \
	VMOVDQU (AX)(DX*1), X1      \
	VINSERTI128 $1, (BX)(DX*1), Y1, Y1 \
	VMOVDQU (AX)(DX*2), X2      \
	VINSERTI128 $1, (BX)(DX*2), Y2, Y2 \
	VMOVDQU (AX)(R9*1), X3      \
	VINSERTI128 $1, (BX)(R9*1), Y3, Y3 \
	LEAQ (AX)(DX*4), AX         \
	LEAQ (BX)(DX*4), BX         \
	VMOVDQU (AX), X4            \
	VINSERTI128 $1, (BX), Y4, Y4 \
	VMOVDQU (AX)(DX*1), X5      \
	VINSERTI128 $1, (BX)(DX*1), Y5, Y5 \
	VMOVDQU (AX)(DX*2), X6      \
	VINSERTI128 $1, (BX)(DX*2), Y6, Y6 \
	VMOVDQU (AX)(R9*1), X7      \
	VINSERTI128 $1, (BX)(R9*1), Y7, Y7 \
	VPUNPCKLBW Y1, Y0, Y0       \
	VPUNPCKLBW Y3, Y2, Y2       \
	VPUNPCKLBW Y5, Y4, Y4       \
	VPUNPCKLBW Y7, Y6, Y6       \
	VPUNPCKHWD Y2, Y0, Y1       \
	VPUNPCKLWD Y2, Y0, Y0       \
	VPUNPCKHWD Y6, Y4, Y5       \
	VPUNPCKLWD Y6, Y4, Y4       \
	VPUNPCKHDQ Y4, Y0, Y2       \
	VPUNPCKLDQ Y4, Y0, Y0       \
	VPUNPCKHDQ Y5, Y1, Y3       \
	VPUNPCKLDQ Y5, Y1, Y1       \
	VPERMQ $0xD8, Y0, Y0        \
	VPERMQ $0xD8, Y2, Y2        \
	VPERMQ $0xD8, Y1, Y1        \
	VPERMQ $0xD8, Y3, Y3        \
	VMOVDQU Y0, lines-256+16*line(SP) \
	VMOVDQU Y2, lines-224+16*line(SP) \
	VMOVDQU Y1, lines-192+16*line(SP) \
	VMOVDQU Y3, lines-160+16*line(SP)

// READPAIR reads two lines from the buffer and joins their samples.
#define READPAIR(offset, to, small) \
	VMOVDQU     lines-256+(offset)*16(SP), small         \
	VINSERTI128 $1, lines-240+(offset)*16(SP), to, to    \
	VPERMQ      $0xD8, to, to                          \
	VPSHUFB     Y15, to, to

// WRITEROWS writes four rows with 8 samples: a and b from the first half of the vector, and c and d from the second half.
#define WRITEROWS(from, small, a, b, c, d) \
	VMOVQ        small, a          \
	VPEXTRQ      $1, small, b      \
	VEXTRACTI128 $1, from, small   \
	VMOVQ        small, c          \
	VPEXTRQ      $1, small, d

// WRITECOLUMNS is the opposite of READCOLUMNS.
#define WRITECOLUMNS(line) \
	VMOVDQU joinHalves8<>(SB), Y15 \
	READPAIR(line, Y0, X0)      \
	READPAIR(line+2, Y1, X1)    \
	READPAIR(line+4, Y2, X2)    \
	READPAIR(line+6, Y3, X3)    \
	VPUNPCKHWD Y1, Y0, Y4       \
	VPUNPCKLWD Y1, Y0, Y0       \
	VPUNPCKHWD Y3, Y2, Y5       \
	VPUNPCKLWD Y3, Y2, Y2       \
	VPUNPCKHDQ Y2, Y0, Y1       \
	VPUNPCKLDQ Y2, Y0, Y0       \
	VPUNPCKHDQ Y5, Y4, Y3       \
	VPUNPCKLDQ Y5, Y4, Y2       \
	MOVQ R10, AX                \
	LEAQ (R10)(DX*8), BX        \
	WRITEROWS(Y0, X0, (AX), (AX)(DX*1), (BX), (BX)(DX*1)) \
	WRITEROWS(Y1, X1, (AX)(DX*2), (AX)(R9*1), (BX)(DX*2), (BX)(R9*1)) \
	LEAQ (AX)(DX*4), AX         \
	LEAQ (BX)(DX*4), BX         \
	WRITEROWS(Y2, X2, (AX), (AX)(DX*1), (BX), (BX)(DX*1)) \
	WRITEROWS(Y3, X3, (AX)(DX*2), (AX)(R9*1), (BX)(DX*2), (BX)(R9*1))

// filterLinesAsm filters the 16 samples of each line.
//
// DI is the address of the first line after the edge, DX is the distance between two lines, and SI is the address of
// edgeLimits. The result in R8 is the number of samples at each side of the edge that can have new values. The function changes
// AX, BX, CX, R9 and all vectors.
TEXT filterLinesAsm<>(SB), NOSPLIT, $0-0
	LEAQ (DX)(DX*2), R9
	MOVQ DX, AX
	SHLQ $3, AX
	NEGQ AX
	ADDQ DI, AX
	LEAQ (AX)(DX*4), BX
	LEAQ (DI)(DX*4), CX
	XORL R8, R8

	VMOVDQU LINE4, X0
	VMOVDQU LINE5, X1
	VMOVDQU LINE6, X2
	VMOVDQU LINE7, X3
	VMOVDQU LINE8, X4
	VMOVDQU LINE9, X5
	VMOVDQU LINE10, X6
	VMOVDQU LINE11, X7

	// X8 is the largest difference of the two samples at each side of the edge. X11 is the mask of the lines to filter.
	DIFFERENCE(X2, X3, X9, X8)
	MORE(X5, X4, X9, X10, X8)
	VMOVDQA X8, X11
	MORE(X0, X1, X9, X10, X11)
	MORE(X1, X2, X9, X10, X11)
	MORE(X6, X5, X9, X10, X11)
	MORE(X7, X6, X9, X10, X11)
	DIFFERENCE(X3, X4, X9, X12)
	DIFFERENCE(X2, X5, X9, X13)
	VPSRLW   $1, X13, X13
	VPAND    bytes127<>(SB), X13, X13
	VPADDUSB X12, X12, X12
	VPADDUSB X13, X12, X12
	LIMIT(INSIDE, X9)
	LIMIT(EDGE, X10)
	LIMIT(WIDTH4, X14)
	VPXOR    X15, X15, X15
	VPSUBUSB X9, X11, X11
	VPSUBUSB X10, X12, X12
	VPOR     X12, X11, X11
	VPCMPEQB X15, X11, X11
	VPAND    X14, X11, X11
	VPTEST   X11, X11
	JEQ      done
	MOVL     $2, R8

	// X12 is the mask of the lines that are almost flat.
	VMOVDQA  X8, X12
	MORE(X1, X3, X9, X10, X12)
	MORE(X0, X3, X9, X10, X12)
	MORE(X6, X4, X9, X10, X12)
	MORE(X7, X4, X9, X10, X12)
	LIMIT(WIDTH8, X14)
	VPSUBUSB bytes1<>(SB), X12, X12
	VPCMPEQB X15, X12, X12
	VPAND    X11, X12, X12
	VPAND    X14, X12, X12
	VPANDN   X11, X12, X13
	VPTEST   X13, X13
	JEQ      flat

	// Change one or two samples at each side for the lines in X13. X8 is the mask of the lines without details at the edge.
	// A sample without its half range is a number with a sign. Then all results have the correct limits.
	LIMIT(HIGH, X9)
	VPSUBUSB X9, X8, X8
	VPCMPEQB X15, X8, X8
	VPXOR    bytes128<>(SB), X2, X9
	VPXOR    bytes128<>(SB), X5, X10
	VPSUBSB  X10, X9, X11
	VPANDN   X11, X8, X11
	VPXOR    bytes128<>(SB), X3, X14
	VPXOR    bytes128<>(SB), X4, X15
	VPSUBSB  X14, X15, X10
	VPADDSB  X10, X11, X11
	VPADDSB  X10, X11, X11
	VPADDSB  X10, X11, X11
	VPAND    X13, X11, X11
	VPAND    X13, X8, X8

	// X10 is (X11+4)/8 and X13 is (X11+3)/8. The value 16 stands for zero.
	VPADDSB  bytes4<>(SB), X11, X10
	VPADDSB  bytes3<>(SB), X11, X13
	VPXOR    bytes128<>(SB), X10, X10
	VPXOR    bytes128<>(SB), X13, X13
	VPSRLW   $3, X10, X10
	VPSRLW   $3, X13, X13
	VPAND    bytes31<>(SB), X10, X10
	VPAND    bytes31<>(SB), X13, X13
	VPSUBB   bytes16<>(SB), X13, X13
	VPADDSB  X13, X14, X14
	VPSUBB   bytes16<>(SB), X10, X13
	VPSUBSB  X13, X15, X15
	VPXOR    bytes128<>(SB), X14, X14
	VPXOR    bytes128<>(SB), X15, X15
	VMOVDQU  X14, LINE7
	VMOVDQU  X15, LINE8

	// The outer samples change by half of this.
	VPAVGB   bytes16<>(SB), X10, X10
	VPSUBB   bytes16<>(SB), X10, X10
	VPAND    X8, X10, X10
	VPADDSB  X10, X9, X9
	VPXOR    bytes128<>(SB), X5, X11
	VPSUBSB  X10, X11, X11
	VPXOR    bytes128<>(SB), X9, X9
	VPXOR    bytes128<>(SB), X11, X11
	VMOVDQU  X9, LINE6
	VMOVDQU  X11, LINE9

flat:
	VPTEST   X12, X12
	JEQ      done
	// X13 is the mask of the lines that are flat for 8 samples at each side.
	LIMIT(WIDTH16, X13)
	VPAND    X12, X13, X13
	VPTEST   X13, X13
	JEQ      short
	VPXOR    X15, X15, X15
	VPXOR    X14, X14, X14
	VMOVDQU  LINE0, X8
	MORE(X8, X3, X9, X10, X14)
	VMOVDQU  LINE15, X8
	MORE(X8, X4, X9, X10, X14)
	VMOVDQU  LINE1, X8
	MORE(X8, X3, X9, X10, X14)
	VMOVDQU  LINE14, X8
	MORE(X8, X4, X9, X10, X14)
	VMOVDQU  LINE2, X8
	MORE(X8, X3, X9, X10, X14)
	VMOVDQU  LINE13, X8
	MORE(X8, X4, X9, X10, X14)
	VMOVDQU  LINE3, X8
	MORE(X8, X3, X9, X10, X14)
	VMOVDQU  LINE12, X8
	MORE(X8, X4, X9, X10, X14)
	VPSUBUSB bytes1<>(SB), X14, X14
	VPCMPEQB X15, X14, X14
	VPAND    X14, X13, X13
	VPANDN   X12, X13, X12 // The two masks do not have the same lines.
	VPTEST   X12, X12
	JEQ      wide

short:
	MOVL $3, R8
	VPMOVZXBW X0, Y0
	VPMOVZXBW X1, Y1
	VPMOVZXBW X2, Y2
	VPMOVZXBW X3, Y3
	VPMOVZXBW X4, Y4
	VPMOVZXBW X5, Y5
	VPMOVZXBW X6, Y6
	VPMOVZXBW X7, Y7
	VPADDW Y0, Y0, Y8
	VPADDW Y0, Y8, Y8
	VPADDW Y1, Y8, Y8
	VPADDW Y2, Y8, Y8
	VPADDW Y3, Y8, Y8
	VPADDW Y4, Y8, Y8
	VPADDW words4<>(SB), Y8, Y8
	SMOOTH4(Y1, LINE5)
	SLIDE(Y5, Y0)
	SMOOTH4(Y2, LINE6)
	SLIDE(Y6, Y0)
	SMOOTH4(Y3, LINE7)
	SLIDE(Y7, Y0)
	SMOOTH4(Y4, LINE8)
	SLIDE(Y7, Y1)
	SMOOTH4(Y5, LINE9)
	SLIDE(Y7, Y2)
	SMOOTH4(Y6, LINE10)
	VPTEST X13, X13
	JEQ    done

wide:
	// The lines in X13 still have their original samples. Y0 to Y6 are the first 7 lines, and Y7 is the last line.
	MOVL $7, R8
	VPMOVZXBW LINE0, Y0
	VPMOVZXBW LINE1, Y1
	VPMOVZXBW LINE2, Y2
	VPMOVZXBW LINE3, Y3
	VPMOVZXBW LINE4, Y4
	VPMOVZXBW LINE5, Y5
	VPMOVZXBW LINE6, Y6
	VPMOVZXBW LINE15, Y7
	VPSLLW $3, Y0, Y8
	VPSUBW Y0, Y8, Y8
	VPADDW Y1, Y8, Y8
	VPADDW Y2, Y8, Y8
	VPADDW Y3, Y8, Y8
	VPADDW Y4, Y8, Y8
	VPADDW Y5, Y8, Y8
	VPADDW Y6, Y8, Y8
	VPMOVZXBW LINE7, Y9
	VPADDW Y9, Y8, Y8
	VPMOVZXBW LINE8, Y9
	VPADDW Y9, Y8, Y8
	VPADDW words8<>(SB), Y8, Y8
	SMOOTH8(LINE1)
	SLIDELINE(LINE9, Y0)
	SMOOTH8(LINE2)
	SLIDELINE(LINE10, Y0)
	SMOOTH8(LINE3)
	SLIDELINE(LINE11, Y0)
	SMOOTH8(LINE4)
	SLIDELINE(LINE12, Y0)
	SMOOTH8(LINE5)
	SLIDELINE(LINE13, Y0)
	SMOOTH8(LINE6)
	SLIDELINE(LINE14, Y0)
	SMOOTH8(LINE7)
	SLIDE(Y7, Y0)
	SMOOTH8(LINE8)
	SLIDE(Y7, Y1)
	SMOOTH8(LINE9)
	SLIDE(Y7, Y2)
	SMOOTH8(LINE10)
	SLIDE(Y7, Y3)
	SMOOTH8(LINE11)
	SLIDE(Y7, Y4)
	SMOOTH8(LINE12)
	SLIDE(Y7, Y5)
	SMOOTH8(LINE13)
	SLIDE(Y7, Y6)
	SMOOTH8(LINE14)

done:
	VZEROUPPER
	RET

// func edgeBetweenRows(pix *uint8, stride int, limits *edgeLimits)
TEXT ·edgeBetweenRows(SB), NOSPLIT, $0-24
	MOVQ pix+0(FP), DI
	MOVQ stride+8(FP), DX
	MOVQ limits+16(FP), SI
	CALL filterLinesAsm<>(SB)
	RET

// func edgeBetweenColumns(pix *uint8, stride int, limits *edgeLimits, wide bool)
TEXT ·edgeBetweenColumns(SB), NOSPLIT, $256-25
	MOVQ pix+0(FP), R10
	MOVQ stride+8(FP), DX
	MOVQ limits+16(FP), SI
	MOVBLZX wide+24(FP), R11
	LEAQ (DX)(DX*2), R9
	TESTL R11, R11
	JNE  read16
	SUBQ $4, R10
	READCOLUMNS(4)
	JMP  filter

read16:
	SUBQ $8, R10
	READCOLUMNS(0)
	ADDQ $8, R10
	READCOLUMNS(8)
	SUBQ $4, R10

filter:
	// R10 is the address of the fourth sample before the edge.
	MOVQ DX, R12
	LEAQ lines-128(SP), DI
	MOVQ $16, DX
	CALL filterLinesAsm<>(SB)
	MOVQ R12, DX
	LEAQ (DX)(DX*2), R9
	CMPL R8, $3
	JHI  write16
	TESTL R8, R8
	JEQ  end
	WRITECOLUMNS(4)
end:
	VZEROUPPER
	RET

write16:
	SUBQ $4, R10
	WRITECOLUMNS(0)
	ADDQ $8, R10
	WRITECOLUMNS(8)
	VZEROUPPER
	RET
