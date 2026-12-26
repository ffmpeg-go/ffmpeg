// H.264: assembly code for arithmetic decoding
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

// Based on libavcodec/x86/h264_cabac.c in FFmpeg 9.1.

//go:build ffasm && goexperiment.simd

#include "textflag.h"

// READ reads one symbol. R15 is the address of the context. The lowest bit of AX is the symbol.
// DI: the decoder, R8: value, R9: spare bits, R10: width, R12: lessProbableRange, R13: nextState.
#define READ(ready) \
	MOVBLZX (R15), AX            \
	MOVL    R10, BX              \
	ANDL    $0xC0, BX            \
	MOVL    AX, DX               \
	ANDL    $127, DX             \
	LEAQ    (DX)(BX*2), BX       \
	MOVBLZX (R12)(BX*1), BX      \
	SUBL    BX, R10              \
	SHLXQ   R9, R10, DX          \
	MOVQ    R8, CX               \
	SUBQ    DX, CX               \
	CMOVQCC CX, R8               \
	CMOVLCC BX, R10              \
	SBBL    CX, CX               \
	NOTL    CX                   \
	XORL    CX, AX               \
	MOVBLZX AX, DX               \
	XORL    $0x80, DX            \
	MOVBLZX (R13)(DX*1), DX      \
	MOVB    DX, (R15)            \
	LZCNTL  R10, CX              \
	SUBL    $23, CX              \
	SHLXL   CX, R10, R10         \
	SUBQ    CX, R9               \
	JGE     ready                \
	MOVQ    48(DI), CX           \
	MOVQ    24(DI), DX           \
	MOVL    (DX)(CX*1), DX       \
	BSWAPL  DX                   \
	SHLQ    $32, R8              \
	ORQ     DX, R8               \
	ADDQ    $4, CX               \
	MOVQ    CX, 48(DI)           \
	ADDQ    $32, R9

// func positionsBMI2(a *arithmetic, significant, last *uint8, offsets *uint8, length int, ends *uint8, to *uint8) int
TEXT ·positionsBMI2(SB), NOSPLIT, $0-64
	MOVQ a+0(FP), DI
	MOVQ to+48(FP), SI
	MOVQ 0(DI), R8
	MOVQ 8(DI), R9
	MOVL 16(DI), R10
	LEAQ ·lessProbableRange(SB), R12
	LEAQ ·nextState(SB), R13
	XORL R11, R11

next:
	MOVQ    offsets+24(FP), CX
	MOVBLZX (CX)(R11*1), R15
	ADDQ    significant+8(FP), R15
	READ(found)

found:
	TESTB $1, AX
	JEQ   continue
	MOVB  R11, (SI)
	INCQ  SI
	MOVQ    ends+40(FP), CX
	MOVBLZX (CX)(R11*1), R15
	ADDQ    last+16(FP), R15
	READ(final)

final:
	TESTB $1, AX
	JNE   end

continue:
	INCQ R11
	CMPQ R11, length+32(FP)
	JLT  next
	MOVB R11, (SI)
	INCQ SI

end:
	MOVQ R8, 0(DI)
	MOVQ R9, 8(DI)
	MOVL R10, 16(DI)
	SUBQ to+48(FP), SI
	MOVQ SI, ret+56(FP)
	RET
