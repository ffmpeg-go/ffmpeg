// dav1d, assembly code for the prediction from other pictures
// Copyright © 2018-2021, VideoLAN and dav1d authors
// Copyright © 2018-2021, Two Orioles, LLC
// The file avcodec/dav1d/COPYING has the licence.

// The methods are from src/x86/mc_avx2.asm in dav1d 1.x.

//go:build ffasm && goexperiment.simd

#include "textflag.h"

// The next macros use these registers: SI is the sample for the first tap, R13 is the sample for the fifth tap, CX is the distance
// between two taps, R8 is three times this distance, DX is the output. Y8 to Y11 have the pairs of taps, Y12 is the number for the
// round operation, X13 is the shift.

// PAIR multiplies the samples of two taps and adds the products to low and high.
#define PAIR(from0, from1, taps, a, b, t, low, high, UNPACKLOW, UNPACKHIGH, MULTIPLY, ADD) \
	VMOVDQU from0, a      \
	VMOVDQU from1, b      \
	UNPACKLOW b, a, t     \
	UNPACKHIGH b, a, a    \
	MULTIPLY taps, t, t   \
	MULTIPLY taps, a, a   \
	ADD t, low, low       \
	ADD a, high, high

#define WIDE_BYTES(from0, from1, taps) PAIR(from0, from1, taps, Y0, Y1, Y2, Y4, Y5, VPUNPCKLBW, VPUNPCKHBW, VPMADDUBSW, VPADDW)
#define BYTES_16(from0, from1, taps) PAIR(from0, from1, taps, X0, X1, X2, X4, X5, VPUNPCKLBW, VPUNPCKHBW, VPMADDUBSW, VPADDW)
#define WIDE_WORDS(from0, from1, taps) PAIR(from0, from1, taps, Y0, Y1, Y2, Y4, Y5, VPUNPCKLWD, VPUNPCKHWD, VPMADDWD, VPADDD)
#define WORDS_8(from0, from1, taps) PAIR(from0, from1, taps, X0, X1, X2, X4, X5, VPUNPCKLWD, VPUNPCKHWD, VPMADDWD, VPADDD)

// BYTES_8 is BYTES_16 for 8 columns.
#define BYTES_8(from0, from1, taps) \
	VMOVQ from0, X0        \
	VMOVQ from1, X1        \
	VPUNPCKLBW X1, X0, X0  \
	VPMADDUBSW taps, X0, X0 \
	VPADDW X0, X4, X4

// The next macros add the products of the first two pairs, the third pair, and the fourth pair.
#define PAIRS_2(ONE, f0, f1) \
	ONE((SI), (SI)(CX*1), f0)       \
	ONE((SI)(CX*2), (SI)(R8*1), f1)
#define PAIR_3(ONE, f2) ONE((R13), (R13)(CX*1), f2)
#define PAIR_4(ONE, f3) ONE((R13)(CX*2), (R13)(R8*1), f3)

// The next macros write the output of one step.
#define END_WIDE_BYTES \
	VPSRAW X13, Y4, Y4            \
	VPSRAW X13, Y5, Y5            \
	VPERM2I128 $0x20, Y5, Y4, Y0  \
	VPERM2I128 $0x31, Y5, Y4, Y1  \
	VMOVDQU Y0, (DX)              \
	VMOVDQU Y1, 32(DX)
#define END_BYTES_16 \
	VPSRAW X13, X4, X4   \
	VPSRAW X13, X5, X5   \
	VMOVDQU X4, (DX)     \
	VMOVDQU X5, 16(DX)
#define END_BYTES_8 \
	VPSRAW X13, X4, X4   \
	VMOVDQU X4, (DX)
#define END_WIDE_WORDS \
	VPSRAD X13, Y4, Y4     \
	VPSRAD X13, Y5, Y5     \
	VPACKSSDW Y5, Y4, Y4   \
	VMOVDQU Y4, (DX)
#define END_WORDS_8 \
	VPSRAD X13, X4, X4     \
	VPSRAD X13, X5, X5     \
	VPACKSSDW X5, X4, X4   \
	VMOVDQU X4, (DX)

// ROWS filters all rows. The numbers are the size of the samples of one step, the size of its output, and its number of columns.
#define ROWS(row, column, sum, ONE, END, f0, f1, f2, f3, sampleBytes, outputBytes, columns) \
row:                       \
	MOVQ R9, SI            \
	LEAQ (R9)(CX*4), R13   \
	MOVQ R10, DX           \
	MOVQ DI, AX            \
column:                    \
	VMOVDQA Y12, Y4        \
	VMOVDQA Y12, Y5        \
	PAIRS_2(ONE, f0, f1)   \
	CMPQ R14, $3           \
	JLT  sum               \
	PAIR_3(ONE, f2)        \
	CMPQ R14, $3           \
	JEQ  sum               \
	PAIR_4(ONE, f3)        \
sum:                       \
	END                    \
	ADDQ $sampleBytes, SI  \
	ADDQ $sampleBytes, R13 \
	ADDQ $outputBytes, DX  \
	SUBQ $columns, AX      \
	JGT  column            \
	ADDQ BX, R9            \
	ADDQ R11, R10          \
	DECQ R12               \
	JNZ  row               \
	VZEROUPPER             \
	RET

// ARGUMENTS puts the parameters in registers. AX is the address of the filter.
#define ARGUMENTS \
	MOVQ dst+0(FP), R10     \
	MOVQ stride+8(FP), R11  \
	MOVQ src+16(FP), R9     \
	MOVQ from+24(FP), BX    \
	MOVQ step+32(FP), CX    \
	MOVQ width+40(FP), DI   \
	MOVQ height+48(FP), R12 \
	MOVQ f+56(FP), AX       \
	MOVQ 16(AX), R14        \
	VMOVQ 32(AX), X13       \
	LEAQ (CX)(CX*2), R8

// SUM_16 adds 16 values of two predictions and the number for the round operation in Y12, and multiplies the sum by the factor in Y13.
#define SUM_16(first, second, v) \
	VMOVDQU first, v     \
	VPADDSW second, v, v \
	VPADDSW Y12, v, v    \
	VPMULHW Y13, v, v

// func filterBytes(dst *int16, stride int, src *uint8, from, step, width, height int, f *Filter)
TEXT ·filterBytes(SB), NOSPLIT, $0-64
	ARGUMENTS
	VPBROADCASTW 24(AX), Y12
	VMOVDQU (AX), X0
	VPACKSSWB X0, X0, X0
	VPBROADCASTW X0, Y8
	VPSRLQ $16, X0, X1
	VPBROADCASTW X1, Y9
	VPSRLQ $32, X0, X1
	VPBROADCASTW X1, Y10
	VPSRLQ $48, X0, X1
	VPBROADCASTW X1, Y11
	CMPQ DI, $8
	JLE  narrow
	CMPQ DI, $16
	JLE  middle
	ROWS(wideRow, wideColumn, wideSum, WIDE_BYTES, END_WIDE_BYTES, Y8, Y9, Y10, Y11, 32, 64, 32)
middle:
	ROWS(middleRow, middleColumn, middleSum, BYTES_16, END_BYTES_16, X8, X9, X10, X11, 16, 32, 16)
narrow:
	ROWS(narrowRow, narrowColumn, narrowSum, BYTES_8, END_BYTES_8, X8, X9, X10, X11, 8, 16, 8)

// func filterWords(dst *int16, stride int, src *int16, from, step, width, height int, f *Filter)
TEXT ·filterWords(SB), NOSPLIT, $0-64
	ARGUMENTS
	VPBROADCASTD 24(AX), Y12
	VPBROADCASTD 0(AX), Y8
	VPBROADCASTD 4(AX), Y9
	VPBROADCASTD 8(AX), Y10
	VPBROADCASTD 12(AX), Y11
	CMPQ DI, $8
	JLE  narrow
	ROWS(wideRow, wideColumn, wideSum, WIDE_WORDS, END_WIDE_WORDS, Y8, Y9, Y10, Y11, 32, 32, 16)
narrow:
	ROWS(narrowRow, narrowColumn, narrowSum, WORDS_8, END_WORDS_8, X8, X9, X10, X11, 16, 16, 8)

// func storeBytes(dst *uint8, stride int, src *int16, from, width, height int)
TEXT ·storeBytes(SB), NOSPLIT, $0-48
	MOVQ dst+0(FP), DI
	MOVQ stride+8(FP), R8
	MOVQ src+16(FP), SI
	MOVQ from+24(FP), R9
	MOVQ width+32(FP), R10
	MOVQ height+40(FP), CX
	CMPQ R10, $16
	JLT  narrow
	JEQ  row16
row32:
	XORQ AX, AX
column32:
	VMOVDQU (SI)(AX*2), Y0
	VPACKUSWB 32(SI)(AX*2), Y0, Y0
	VPERMQ $0xD8, Y0, Y0
	VMOVDQU Y0, (DI)(AX*1)
	ADDQ $32, AX
	CMPQ AX, R10
	JLT  column32
	ADDQ R9, SI
	ADDQ R8, DI
	DECQ CX
	JNZ  row32
	VZEROUPPER
	RET
row16:
	VMOVDQU (SI), X0
	VPACKUSWB 16(SI), X0, X0
	VMOVDQU X0, (DI)
	ADDQ R9, SI
	ADDQ R8, DI
	DECQ CX
	JNZ  row16
	VZEROUPPER
	RET
narrow:
	VMOVDQU (SI), X0
	VPACKUSWB X0, X0, X0
	CMPQ R10, $4
	JLT  store2
	JEQ  store4
	VMOVQ X0, (DI)
	JMP  next
store4:
	VMOVD X0, (DI)
	JMP  next
store2:
	VPEXTRW $0, X0, (DI)
next:
	ADDQ R9, SI
	ADDQ R8, DI
	DECQ CX
	JNZ  narrow
	VZEROUPPER
	RET

// func averageAsm(dst unsafe.Pointer, stride int, first, second *int16, from, width, height, size int, round, factor, most int16)
TEXT ·averageAsm(SB), NOSPLIT, $0-70
	MOVQ dst+0(FP), DI
	MOVQ stride+8(FP), R8
	MOVQ first+16(FP), SI
	MOVQ second+24(FP), BX
	MOVQ from+32(FP), R9
	MOVQ width+40(FP), R10
	MOVQ height+48(FP), CX
	VPBROADCASTW round+64(FP), Y12
	VPBROADCASTW factor+66(FP), Y13
	VPBROADCASTW most+68(FP), Y14
	VPXOR X15, X15, X15
	CMPQ size+56(FP), $1
	JNE  words
	CMPQ R10, $16
	JLT  row8
	JEQ  row16
row32:
	XORQ AX, AX
column32:
	SUM_16((SI)(AX*2), (BX)(AX*2), Y0)
	SUM_16(32(SI)(AX*2), 32(BX)(AX*2), Y1)
	VPACKUSWB Y1, Y0, Y0
	VPERMQ $0xD8, Y0, Y0
	VMOVDQU Y0, (DI)(AX*1)
	ADDQ $32, AX
	CMPQ AX, R10
	JLT  column32
	ADDQ R9, SI
	ADDQ R9, BX
	ADDQ R8, DI
	DECQ CX
	JNZ  row32
	VZEROUPPER
	RET
row16:
	SUM_16((SI), (BX), Y0)
	VEXTRACTI128 $1, Y0, X1
	VPACKUSWB X1, X0, X0
	VMOVDQU X0, (DI)
	ADDQ R9, SI
	ADDQ R9, BX
	ADDQ R8, DI
	DECQ CX
	JNZ  row16
	VZEROUPPER
	RET
row8:
	VMOVDQU (SI), X0
	VPADDSW (BX), X0, X0
	VPADDSW X12, X0, X0
	VPMULHW X13, X0, X0
	VPACKUSWB X0, X0, X0
	VMOVQ X0, (DI)
	ADDQ R9, SI
	ADDQ R9, BX
	ADDQ R8, DI
	DECQ CX
	JNZ  row8
	VZEROUPPER
	RET
words:
	CMPQ R10, $16
	JLT  words8
wordsRow:
	XORQ AX, AX
wordsColumn:
	SUM_16((SI)(AX*2), (BX)(AX*2), Y0)
	VPMAXSW Y15, Y0, Y0
	VPMINSW Y14, Y0, Y0
	VMOVDQU Y0, (DI)(AX*2)
	ADDQ $16, AX
	CMPQ AX, R10
	JLT  wordsColumn
	ADDQ R9, SI
	ADDQ R9, BX
	ADDQ R8, DI
	DECQ CX
	JNZ  wordsRow
	VZEROUPPER
	RET
words8:
	VMOVDQU (SI), X0
	VPADDSW (BX), X0, X0
	VPADDSW X12, X0, X0
	VPMULHW X13, X0, X0
	VPMAXSW X15, X0, X0
	VPMINSW X14, X0, X0
	VMOVDQU X0, (DI)
	ADDQ R9, SI
	ADDQ R9, BX
	ADDQ R8, DI
	DECQ CX
	JNZ  words8
	VZEROUPPER
	RET
