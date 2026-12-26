// Discrete cosine transforms for blocks of pictures.
// Copyright (c) 2013-2014 Clément Bœsch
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

// Ported to Go from libavfilter/vf_dctdnoiz.c in FFmpeg 9.1.

package picture

// These transforms need few multiplications. The order of the operations is the same as in FFmpeg, thus the results are equal, bit for bit.

// forwardCosine8 calculates the discrete cosine transform of 8 values.
//
// Parameters:
//   - dst: receives the result.
//   - src: the input.
//   - dstStep, srcStep: the distances between two values.
func forwardCosine8(dst, src []float32, dstStep, srcStep int) {
	_, _ = dst[7*dstStep], src[7*srcStep] // One test of the length is sufficient.
	x00 := src[0] + src[7*srcStep]
	x01 := src[srcStep] + src[6*srcStep]
	x02 := src[2*srcStep] + src[5*srcStep]
	x03 := src[3*srcStep] + src[4*srcStep]
	x04 := src[0] - src[7*srcStep]
	x05 := src[srcStep] - src[6*srcStep]
	x06 := src[2*srcStep] - src[5*srcStep]
	x07 := src[3*srcStep] - src[4*srcStep]
	x08 := x00 + x03
	x09 := x01 + x02
	x0a := x00 - x03
	x0b := x01 - x02
	x0c := float32(1.38703984532215*x04) + float32(0.275899379282943*x07)
	x0d := float32(1.17587560241936*x05) + float32(0.785694958387102*x06)
	x0e := float32(-0.785694958387102*x05) + float32(1.17587560241936*x06)
	x0f := float32(0.275899379282943*x04) - float32(1.38703984532215*x07)
	x10 := float32(0.353553390593274 * (x0c - x0d))
	x11 := float32(0.353553390593274 * (x0e - x0f))
	dst[0] = 0.353553390593274 * (x08 + x09)
	dst[dstStep] = 0.353553390593274 * (x0c + x0d)
	dst[2*dstStep] = float32(0.461939766255643*x0a) + float32(0.191341716182545*x0b)
	dst[3*dstStep] = 0.707106781186547 * (x10 - x11)
	dst[4*dstStep] = 0.353553390593274 * (x08 - x09)
	dst[5*dstStep] = 0.707106781186547 * (x10 + x11)
	dst[6*dstStep] = float32(0.191341716182545*x0a) - float32(0.461939766255643*x0b)
	dst[7*dstStep] = 0.353553390593274 * (x0e + x0f)
}

// inverseCosine8 calculates 8 values from their discrete cosine transform and adds them to dst.
//
// Parameters:
//   - dst: the function adds the result to these values.
//   - src: the input.
//   - dstStep, srcStep: the distances between two values.
func inverseCosine8(dst, src []float32, dstStep, srcStep int) {
	_, _ = dst[7*dstStep], src[7*srcStep] // One test of the length is sufficient.
	x00 := float32(1.4142135623731 * src[0])
	x01 := float32(1.38703984532215*src[srcStep]) + float32(0.275899379282943*src[7*srcStep])
	x02 := float32(1.30656296487638*src[2*srcStep]) + float32(0.541196100146197*src[6*srcStep])
	x03 := float32(1.17587560241936*src[3*srcStep]) + float32(0.785694958387102*src[5*srcStep])
	x04 := float32(1.4142135623731 * src[4*srcStep])
	x05 := float32(-0.785694958387102*src[3*srcStep]) + float32(1.17587560241936*src[5*srcStep])
	x06 := float32(0.541196100146197*src[2*srcStep]) - float32(1.30656296487638*src[6*srcStep])
	x07 := float32(-0.275899379282943*src[srcStep]) + float32(1.38703984532215*src[7*srcStep])
	x09 := x00 + x04
	x0a := x01 + x03
	x0b := float32(1.4142135623731 * x02)
	x0c := x00 - x04
	x0d := x01 - x03
	x0e := float32(0.353553390593274 * (x09 - x0b))
	x0f := float32(0.353553390593274 * (x0c + x0d))
	x10 := float32(0.353553390593274 * (x0c - x0d))
	x11 := float32(1.4142135623731 * x06)
	x12 := x05 + x07
	x13 := x05 - x07
	x14 := float32(0.353553390593274 * (x11 + x12))
	x15 := float32(0.353553390593274 * (x11 - x12))
	x16 := float32(0.5 * x13)
	dst[0] = dst[0] + float32(0.25*(x09+x0b)) + float32(0.353553390593274*x0a)
	dst[dstStep] = dst[dstStep] + float32(0.707106781186547*(x0f+x15))
	dst[2*dstStep] = dst[2*dstStep] + float32(0.707106781186547*(x0f-x15))
	dst[3*dstStep] = dst[3*dstStep] + float32(0.707106781186547*(x0e+x16))
	dst[4*dstStep] = dst[4*dstStep] + float32(0.707106781186547*(x0e-x16))
	dst[5*dstStep] = dst[5*dstStep] + float32(0.707106781186547*(x10-x14))
	dst[6*dstStep] = dst[6*dstStep] + float32(0.707106781186547*(x10+x14))
	dst[7*dstStep] = dst[7*dstStep] + float32(0.25*(x09+x0b)) - float32(0.353553390593274*x0a)
}

// forwardCosine16 calculates the discrete cosine transform of 16 values.
//
// Parameters:
//   - dst: receives the result.
//   - src: the input.
//   - dstStep, srcStep: the distances between two values.
func forwardCosine16(dst, src []float32, dstStep, srcStep int) {
	_, _ = dst[15*dstStep], src[15*srcStep]
	x00 := src[0] + src[15*srcStep]
	x01 := src[srcStep] + src[14*srcStep]
	x02 := src[2*srcStep] + src[13*srcStep]
	x03 := src[3*srcStep] + src[12*srcStep]
	x04 := src[4*srcStep] + src[11*srcStep]
	x05 := src[5*srcStep] + src[10*srcStep]
	x06 := src[6*srcStep] + src[9*srcStep]
	x07 := src[7*srcStep] + src[8*srcStep]
	x08 := src[0] - src[15*srcStep]
	x09 := src[srcStep] - src[14*srcStep]
	x0a := src[2*srcStep] - src[13*srcStep]
	x0b := src[3*srcStep] - src[12*srcStep]
	x0c := src[4*srcStep] - src[11*srcStep]
	x0d := src[5*srcStep] - src[10*srcStep]
	x0e := src[6*srcStep] - src[9*srcStep]
	x0f := src[7*srcStep] - src[8*srcStep]
	x10 := x00 + x07
	x11 := x01 + x06
	x12 := x02 + x05
	x13 := x03 + x04
	x14 := x00 - x07
	x15 := x01 - x06
	x16 := x02 - x05
	x17 := x03 - x04
	x18 := x10 + x13
	x19 := x11 + x12
	x1a := x10 - x13
	x1b := x11 - x12
	x1c := float32(1.38703984532215*x14) + float32(0.275899379282943*x17)
	x1d := float32(1.17587560241936*x15) + float32(0.785694958387102*x16)
	x1e := float32(-0.785694958387102*x15) + float32(1.17587560241936*x16)
	x1f := float32(0.275899379282943*x14) - float32(1.38703984532215*x17)
	x20 := float32(0.25 * (x1c - x1d))
	x21 := float32(0.25 * (x1e - x1f))
	x22 := float32(1.40740373752638*x08) + float32(0.138617169199091*x0f)
	x23 := float32(1.35331800117435*x09) + float32(0.410524527522357*x0e)
	x24 := float32(1.24722501298667*x0a) + float32(0.666655658477747*x0d)
	x25 := float32(1.09320186700176*x0b) + float32(0.897167586342636*x0c)
	x26 := float32(-0.897167586342636*x0b) + float32(1.09320186700176*x0c)
	x27 := float32(0.666655658477747*x0a) - float32(1.24722501298667*x0d)
	x28 := float32(-0.410524527522357*x09) + float32(1.35331800117435*x0e)
	x29 := float32(0.138617169199091*x08) - float32(1.40740373752638*x0f)
	x2a := x22 + x25
	x2b := x23 + x24
	x2c := x22 - x25
	x2d := x23 - x24
	x2e := float32(0.25 * (x2a - x2b))
	x2f := float32(0.326640741219094*x2c) + float32(0.135299025036549*x2d)
	x30 := float32(0.135299025036549*x2c) - float32(0.326640741219094*x2d)
	x31 := x26 + x29
	x32 := x27 + x28
	x33 := x26 - x29
	x34 := x27 - x28
	x35 := float32(0.25 * (x31 - x32))
	x36 := float32(0.326640741219094*x33) + float32(0.135299025036549*x34)
	x37 := float32(0.135299025036549*x33) - float32(0.326640741219094*x34)
	dst[0] = 0.25 * (x18 + x19)
	dst[dstStep] = 0.25 * (x2a + x2b)
	dst[2*dstStep] = 0.25 * (x1c + x1d)
	dst[3*dstStep] = 0.707106781186547 * (x2f - x37)
	dst[4*dstStep] = float32(0.326640741219094*x1a) + float32(0.135299025036549*x1b)
	dst[5*dstStep] = 0.707106781186547 * (x2f + x37)
	dst[6*dstStep] = 0.707106781186547 * (x20 - x21)
	dst[7*dstStep] = 0.707106781186547 * (x2e + x35)
	dst[8*dstStep] = 0.25 * (x18 - x19)
	dst[9*dstStep] = 0.707106781186547 * (x2e - x35)
	dst[10*dstStep] = 0.707106781186547 * (x20 + x21)
	dst[11*dstStep] = 0.707106781186547 * (x30 - x36)
	dst[12*dstStep] = float32(0.135299025036549*x1a) - float32(0.326640741219094*x1b)
	dst[13*dstStep] = 0.707106781186547 * (x30 + x36)
	dst[14*dstStep] = 0.25 * (x1e + x1f)
	dst[15*dstStep] = 0.25 * (x31 + x32)
}

// inverseCosine16 calculates 16 values from their discrete cosine transform and adds them to dst.
//
// Parameters:
//   - dst: the function adds the result to these values.
//   - src: the input.
//   - dstStep, srcStep: the distances between two values.
func inverseCosine16(dst, src []float32, dstStep, srcStep int) {
	_, _ = dst[15*dstStep], src[15*srcStep]
	x00 := float32(1.4142135623731 * src[0])
	x01 := float32(1.40740373752638*src[srcStep]) + float32(0.138617169199091*src[15*srcStep])
	x02 := float32(1.38703984532215*src[2*srcStep]) + float32(0.275899379282943*src[14*srcStep])
	x03 := float32(1.35331800117435*src[3*srcStep]) + float32(0.410524527522357*src[13*srcStep])
	x04 := float32(1.30656296487638*src[4*srcStep]) + float32(0.541196100146197*src[12*srcStep])
	x05 := float32(1.24722501298667*src[5*srcStep]) + float32(0.666655658477747*src[11*srcStep])
	x06 := float32(1.17587560241936*src[6*srcStep]) + float32(0.785694958387102*src[10*srcStep])
	x07 := float32(1.09320186700176*src[7*srcStep]) + float32(0.897167586342636*src[9*srcStep])
	x08 := float32(1.4142135623731 * src[8*srcStep])
	x09 := float32(-0.897167586342636*src[7*srcStep]) + float32(1.09320186700176*src[9*srcStep])
	x0a := float32(0.785694958387102*src[6*srcStep]) - float32(1.17587560241936*src[10*srcStep])
	x0b := float32(-0.666655658477747*src[5*srcStep]) + float32(1.24722501298667*src[11*srcStep])
	x0c := float32(0.541196100146197*src[4*srcStep]) - float32(1.30656296487638*src[12*srcStep])
	x0d := float32(-0.410524527522357*src[3*srcStep]) + float32(1.35331800117435*src[13*srcStep])
	x0e := float32(0.275899379282943*src[2*srcStep]) - float32(1.38703984532215*src[14*srcStep])
	x0f := float32(-0.138617169199091*src[srcStep]) + float32(1.40740373752638*src[15*srcStep])
	x12 := x00 + x08
	x13 := x01 + x07
	x14 := x02 + x06
	x15 := x03 + x05
	x16 := float32(1.4142135623731 * x04)
	x17 := x00 - x08
	x18 := x01 - x07
	x19 := x02 - x06
	x1a := x03 - x05
	x1d := x12 + x16
	x1e := x13 + x15
	x1f := float32(1.4142135623731 * x14)
	x20 := x12 - x16
	x21 := x13 - x15
	x22 := float32(0.25 * (x1d - x1f))
	x23 := float32(0.25 * (x20 + x21))
	x24 := float32(0.25 * (x20 - x21))
	x25 := float32(1.4142135623731 * x17)
	x26 := float32(1.30656296487638*x18) + float32(0.541196100146197*x1a)
	x27 := float32(1.4142135623731 * x19)
	x28 := float32(-0.541196100146197*x18) + float32(1.30656296487638*x1a)
	x29 := float32(0.176776695296637*(x25+x27)) + float32(0.25*x26)
	x2a := float32(0.25 * (x25 - x27))
	x2b := float32(0.176776695296637*(x25+x27)) - float32(0.25*x26)
	x2c := float32(0.353553390593274 * x28)
	x1b := float32(0.707106781186547 * (x2a - x2c))
	x1c := float32(0.707106781186547 * (x2a + x2c))
	x2d := float32(1.4142135623731 * x0c)
	x2e := x0b + x0d
	x2f := x0a + x0e
	x30 := x09 + x0f
	x31 := x09 - x0f
	x32 := x0a - x0e
	x33 := x0b - x0d
	x37 := float32(1.4142135623731 * x2d)
	x38 := float32(1.30656296487638*x2e) + float32(0.541196100146197*x30)
	x39 := float32(1.4142135623731 * x2f)
	x3a := float32(-0.541196100146197*x2e) + float32(1.30656296487638*x30)
	x3b := float32(0.176776695296637*(x37+x39)) + float32(0.25*x38)
	x3c := float32(0.25 * (x37 - x39))
	x3d := float32(0.176776695296637*(x37+x39)) - float32(0.25*x38)
	x3e := float32(0.353553390593274 * x3a)
	x34 := float32(0.707106781186547 * (x3c - x3e))
	x35 := float32(0.707106781186547 * (x3c + x3e))
	x3f := float32(1.4142135623731 * x32)
	x40 := x31 + x33
	x41 := x31 - x33
	x42 := float32(0.25 * (x3f + x40))
	x43 := float32(0.25 * (x3f - x40))
	x44 := float32(0.353553390593274 * x41)
	dst[0] = dst[0] + float32(0.176776695296637*(x1d+x1f)) + float32(0.25*x1e)
	dst[dstStep] = dst[dstStep] + float32(0.707106781186547*(x29+x3d))
	dst[2*dstStep] = dst[2*dstStep] + float32(0.707106781186547*(x29-x3d))
	dst[3*dstStep] = dst[3*dstStep] + float32(0.707106781186547*(x23-x43))
	dst[4*dstStep] = dst[4*dstStep] + float32(0.707106781186547*(x23+x43))
	dst[5*dstStep] = dst[5*dstStep] + float32(0.707106781186547*(x1b-x35))
	dst[6*dstStep] = dst[6*dstStep] + float32(0.707106781186547*(x1b+x35))
	dst[7*dstStep] = dst[7*dstStep] + float32(0.707106781186547*(x22+x44))
	dst[8*dstStep] = dst[8*dstStep] + float32(0.707106781186547*(x22-x44))
	dst[9*dstStep] = dst[9*dstStep] + float32(0.707106781186547*(x1c+x34))
	dst[10*dstStep] = dst[10*dstStep] + float32(0.707106781186547*(x1c-x34))
	dst[11*dstStep] = dst[11*dstStep] + float32(0.707106781186547*(x24+x42))
	dst[12*dstStep] = dst[12*dstStep] + float32(0.707106781186547*(x24-x42))
	dst[13*dstStep] = dst[13*dstStep] + float32(0.707106781186547*(x2b-x3b))
	dst[14*dstStep] = dst[14*dstStep] + float32(0.707106781186547*(x2b+x3b))
	dst[15*dstStep] = dst[15*dstStep] + float32(0.176776695296637*(x1d+x1f)) - float32(0.25*x1e)
}
