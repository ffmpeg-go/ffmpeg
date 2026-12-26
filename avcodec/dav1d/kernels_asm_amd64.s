// dav1d, assembly code for the directional filter
// Copyright © 2018-2021, VideoLAN and dav1d authors
// Copyright © 2018-2021, Two Orioles, LLC
// The file COPYING has the licence.

// The method is from src/x86/cdef_avx2.asm in dav1d 1.x.

//go:build ffasm && goexperiment.simd

#include "textflag.h"

DATA words8<>+0(SB)/8, $0x0008000800080008
GLOBL words8<>(SB), RODATA|NOPTR, $8

// STORE writes the two halves of a register to two rows.
#define STORE(MOVE, from, other) \
	MOVE from, (DI)         \
	MOVE other, (DI)(R12*1)

// func filterAlongAsm(dst *uint8, stride int, src *int16, from int, taps *alongTap, count, width, height, size int)
TEXT ·filterAlongAsm(SB), NOSPLIT, $0-72
	MOVQ dst+0(FP), DI
	MOVQ stride+8(FP), R12
	MOVQ src+16(FP), SI
	MOVQ from+24(FP), BX
	MOVQ taps+32(FP), AX
	MOVQ count+40(FP), CX
	MOVQ height+56(FP), DX
	VPBROADCASTQ words8<>(SB), Y12
	// R13 is the size of the output in a row: 4, 8 or 16 bytes.
	MOVQ width+48(FP), R13
	IMULQ size+64(FP), R13
rows: // Two rows of the block are in one vector.
	VMOVDQU (SI), X0
	VINSERTI128 $1, (SI)(BX*1), Y0, Y0
	VMOVDQA Y0, Y1
	VMOVDQA Y0, Y2
	VPXOR X3, X3, X3
	MOVQ AX, R8
	MOVQ CX, R9
tap:
	MOVQ (R8), R10
	ADDQ SI, R10
	VMOVDQU (R10), X4
	VINSERTI128 $1, (R10)(BX*1), Y4, Y4
	VPMINUW Y4, Y1, Y1
	VPMAXSW Y4, Y2, Y2
	VPSUBW Y0, Y4, Y5
	VPABSW Y5, Y6
	VMOVQ 8(R8), X7
	VPSRLW X7, Y6, Y7
	VPBROADCASTW 16(R8), Y8
	VPSUBUSW Y7, Y8, Y8
	VPMINUW Y8, Y6, Y6
	VPSIGNW Y5, Y6, Y6
	VPBROADCASTW 18(R8), Y8
	VPMULLW Y8, Y6, Y6
	VPADDW Y6, Y3, Y3
	ADDQ $24, R8
	DECQ R9
	JNZ  tap
	VPSRAW $15, Y3, Y4
	VPADDW Y4, Y3, Y3
	VPADDW Y12, Y3, Y3
	VPSRAW $4, Y3, Y3
	VPADDW Y3, Y0, Y0
	VPMAXSW Y1, Y0, Y0
	VPMINSW Y2, Y0, Y0
	VEXTRACTI128 $1, Y0, X1
	CMPQ size+64(FP), $1
	JNE  words
	VPACKUSWB X0, X0, X0
	VPACKUSWB X1, X1, X1
words:
	CMPQ R13, $8
	JLT  store4
	JEQ  store8
	STORE(VMOVDQU, X0, X1)
	JMP  next
store4:
	STORE(VMOVD, X0, X1)
	JMP  next
store8:
	STORE(VMOVQ, X0, X1)
next:
	LEAQ (SI)(BX*2), SI
	LEAQ (DI)(R12*2), DI
	SUBQ $2, DX
	JGT  rows
	VZEROUPPER
	RET
