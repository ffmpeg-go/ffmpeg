// The parts that filters with single and double precision have in common.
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

// Ported to Go from libavfilter/af_adynamicequalizer.c in FFmpeg 9.1.

package sound

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// real is a floating-point sample.
type real interface{ float32 | float64 }

// realFormats contains the planar formats with floating-point samples.
var realFormats = []avutil.SampleFormat{avutil.SampleFloatPlanar, avutil.SampleDoublePlanar}

// precisionNames has the values of the option precision, which are indexes in [precisionFormats].
var precisionNames = map[string]int{"auto": 0, "float": 1, "double": 2}

// precisionFormats returns the formats for a value of the option precision.
//
// Parameters:
//   - o: the options.
func precisionFormats(o *avutil.Options) []avutil.SampleFormat {
	switch o.NamedInt("precision", 0, 0, 2, precisionNames) {
	case 1:
		return realFormats[:1]
	case 2:
		return realFormats[1:]
	}
	return realFormats
}

// change changes the samples of a frame. If the timeline disables the filter, the function updates its state only.
type change func(frame *avutil.Frame, disabled bool)

// realProcessor is a [processor] that has one version for each precision.
type realProcessor struct {
	single, double func(in *avfilter.Link) change // These functions prepare a version for the input.
	run            change                         // It is nil if the filter has no effect for the input.
}

// configure implements [processor].
func (r *realProcessor) configure(in *avfilter.Link) error {
	if in.SampleFormat == avutil.SampleDoublePlanar {
		r.run = r.double(in)
	} else {
		r.run = r.single(in)
	}
	return nil
}

// process implements [processor].
func (r *realProcessor) process(frame *avutil.Frame, disabled bool) {
	if r.run != nil {
		r.run(frame, disabled)
	}
}

// realMath contains mathematical functions for one precision. Single precision has its own functions, because the last bit of
// their results is different.
type realMath[F real] struct {
	sqrt, sin, cos, tan, atan, tanh, erf, exp, exp2, exp10, log2, log10 func(F) F
	pow                                                                 func(x, y F) F
}

// These variables contain the functions for the two precisions.
var (
	singleMath = &realMath[float32]{
		sqrt: func(x float32) float32 { return float32(math.Sqrt(float64(x))) },
		sin:  libm.Sin32, cos: libm.Cos32, tan: libm.Tan32, atan: libm.Atan32, tanh: libm.Tanh32, erf: libm.Erf32,
		exp: libm.Exp32, exp2: libm.Exp232, log2: libm.Log232, log10: libm.Log1032, pow: libm.Pow32,
		exp10: func(x float32) float32 { return libm.Exp232(float32(math.Ln10 / math.Ln2 * float64(x))) },
	}
	doubleMath = &realMath[float64]{
		sqrt: math.Sqrt, sin: libm.Sin, cos: libm.Cos, tan: libm.Tan, tanh: libm.Tanh, erf: libm.Erf,
		atan: libm.FastAtan, exp: libm.FastExp, exp2: libm.FastExp2, log2: libm.FastLog2, log10: libm.Log10, pow: libm.FastPow,
		exp10: func(x float64) float64 { return libm.FastExp2(float64(math.Ln10 / math.Ln2 * x)) },
	}
)

// mathOf returns the functions for a precision.
func mathOf[F real]() *realMath[F] {
	if m, ok := any(singleMath).(*realMath[F]); ok {
		return m
	}
	return any(doubleMath).(*realMath[F])
}

// limited returns the nearest number in a range. If the number is not valid, the result is the lowest number, as in FFmpeg.
//
// Parameters:
//   - x: the number.
//   - low, high: the limits of the range.
func limited[F real](x, low, high F) F {
	if !(x > low) {
		return low
	}
	return min(x, high)
}
