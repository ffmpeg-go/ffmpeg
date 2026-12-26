// options of the picture scaler
// Copyright (C) 2001-2011 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libswscale/options.c and libswscale/swscale.h in FFmpeg 9.1.

package swscale

import (
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// Flags selects the scaling algorithm and changes how the scaler works.
type Flags int

// These flags select the algorithm. Use only one of them.
const (
	FastBilinear Flags = 1 << iota
	Bilinear
	Bicubic
	Experimental
	Point
	Area
	Bicublin // Bicubic for luma and bilinear for chroma.
	Gauss
	Sinc
	Lanczos
	Spline
	Strict          // Make an error if the properties of the colors are not known.
	PrintInfo       // Kept for compatibility. It has no effect.
	FullChromaInt   // Calculate the chroma of each output pixel, not of each pair of pixels.
	FullChromaInput // Use the chroma of all input pixels.
	_
	_
	_
	AccurateRounding // Prefer correct rounding to speed.
	BitExact         // Give the same output on each machine.
	Unstable         // Kept for compatibility. It has no effect.

	ErrorDiffusion Flags = 1 << 23 // An old name for the dither method of the same name.

	algorithms = FastBilinear | Bilinear | Bicubic | Experimental | Point | Area | Bicublin | Gauss | Sinc |
		Lanczos | Spline

	chromaDropShift = 16
	chromaDropMask  = 3 << chromaDropShift // The number of times to divide the vertical chroma by two.
)

// Algorithm selects one algorithm for luma or for chroma.
type Algorithm int

const (
	AlgorithmAuto Algorithm = iota // Use the algorithm from the flags.
	AlgorithmBilinear
	AlgorithmBicubic
	AlgorithmPoint
	AlgorithmArea
	AlgorithmGaussian
	AlgorithmSinc
	AlgorithmLanczos
	AlgorithmSpline
)

// flag returns the flag for the same algorithm.
//
// Parameters:
//   - fallback: the result for AlgorithmAuto.
func (a Algorithm) flag(fallback Flags) Flags {
	flags := [...]Flags{fallback, Bilinear, Bicubic, Point, Area, Gauss, Sinc, Lanczos, Spline}
	if a < 0 || int(a) >= len(flags) {
		return fallback
	}
	return flags[a]
}

// Dither selects how to hide the errors of rounding to a small number of colors.
type Dither int

const (
	DitherNone Dither = iota
	DitherAuto
	DitherBayer
	DitherErrorDiffusion
	DitherAdd
	DitherXor
)

// AlphaBlend selects what is behind a transparent picture when the output has no alpha.
type AlphaBlend int

const (
	AlphaIgnore AlphaBlend = iota
	AlphaUniform
	AlphaCheckerboard
)

// Intent selects the method for colors that the output cannot show.
type Intent int

const (
	IntentPerceptual Intent = iota
	IntentRelativeColorimetric
	IntentSaturation
	IntentAbsoluteColorimetric
)

// DefaultParameter is the value of a parameter of an algorithm that the caller does not set.
const DefaultParameter = 123456.0

// AutoChromaPosition is the value of a chroma position that comes from the properties of the frame.
const AutoChromaPosition = -513

// ChromaPosition is the position of the chroma samples, in 1/256 of the distance between two luma samples.
type ChromaPosition struct{ X, Y int }

// Options controls a [Context]. [DefaultOptions] gives the usual values.
type Options struct {
	Flags        Flags
	Luma, Chroma Algorithm
	Parameters   [2]float64 // The parameters of the algorithm.
	Dither       Dither
	AlphaBlend   AlphaBlend
	Gamma        bool // Scale in linear light.
	Intent       Intent
	Threads      int // The largest number of parts to calculate at the same time. Zero is for all processors.

	InputChroma, OutputChroma ChromaPosition

	LumaFilter []float64 // An additional filter for the luma of the source, in the two directions. It can be empty.
}

// DefaultOptions returns the options of FFmpeg.
func DefaultOptions() Options {
	auto := ChromaPosition{AutoChromaPosition, AutoChromaPosition}
	return Options{
		Flags: Bicubic, Parameters: [2]float64{DefaultParameter, DefaultParameter}, Dither: DitherAuto,
		Intent: IntentRelativeColorimetric, Threads: 1, InputChroma: auto, OutputChroma: auto,
	}
}

// flagNames gives the names of the flags in FFmpeg.
var flagNames = map[string]Flags{
	"fast_bilinear": FastBilinear, "bilinear": Bilinear, "bicubic": Bicubic, "experimental": Experimental,
	"neighbor": Point, "area": Area, "bicublin": Bicublin, "gauss": Gauss, "sinc": Sinc, "lanczos": Lanczos,
	"spline": Spline, "print_info": PrintInfo, "accurate_rnd": AccurateRounding, "full_chroma_int": FullChromaInt,
	"full_chroma_inp": FullChromaInput, "bitexact": BitExact, "error_diffusion": ErrorDiffusion,
	"unstable": Unstable, "strict": Strict,
}

// algorithmNames gives the names of the algorithms in FFmpeg.
var algorithmNames = map[string]Algorithm{
	"auto": AlgorithmAuto, "bilinear": AlgorithmBilinear, "bicubic": AlgorithmBicubic, "point": AlgorithmPoint,
	"neighbor": AlgorithmPoint, "area": AlgorithmArea, "gaussian": AlgorithmGaussian, "sinc": AlgorithmSinc,
	"lanczos": AlgorithmLanczos, "spline": AlgorithmSpline,
}

// OptionNames lists the names that [ParseOptions] reads.
var OptionNames = strings.Fields(`sws_flags scaler scaler_sub param0 param1 sws_dither alphablend gamma intent threads
	src_h_chr_pos src_v_chr_pos dst_h_chr_pos dst_v_chr_pos`)

// ParseFlags reads an option that contains flags.
//
// Parameters:
//   - o: the set of options.
//   - name: the name of the option.
//   - value: the default flags.
func ParseFlags(o *avutil.Options, name string, value Flags) Flags {
	return avutil.Flags(o, name, value, flagNames)
}

// ParseOptions reads the options that have the names of FFmpeg. The caller must read the error from o.
//
// Parameters:
//   - o: the set of options.
func ParseOptions(o *avutil.Options) Options {
	options := DefaultOptions()
	options.Flags = ParseFlags(o, "sws_flags", options.Flags)
	options.Luma = avutil.Choice(o, "scaler", options.Luma, algorithmNames)
	options.Chroma = avutil.Choice(o, "scaler_sub", options.Chroma, algorithmNames)
	for i, name := range []string{"param0", "param1"} {
		options.Parameters[i] = o.Float(name, options.Parameters[i], math.MinInt32, math.MaxInt32)
	}
	options.Dither = avutil.Choice(o, "sws_dither", options.Dither, map[string]Dither{
		"none": DitherNone, "auto": DitherAuto, "bayer": DitherBayer, "ed": DitherErrorDiffusion,
		"a_dither": DitherAdd, "x_dither": DitherXor,
	})
	options.AlphaBlend = avutil.Choice(o, "alphablend", options.AlphaBlend, map[string]AlphaBlend{
		"none": AlphaIgnore, "uniform_color": AlphaUniform, "checkerboard": AlphaCheckerboard,
	})
	options.Gamma = o.Bool("gamma", options.Gamma)
	options.Intent = avutil.Choice(o, "intent", options.Intent, map[string]Intent{
		"perceptual": IntentPerceptual, "relative_colorimetric": IntentRelativeColorimetric,
		"saturation": IntentSaturation, "absolute_colorimetric": IntentAbsoluteColorimetric,
	})
	options.Threads = avutil.Option(o, "threads", options.Threads, func(s string) (int, error) {
		if s == "auto" {
			return 0, nil
		}
		count := avutil.NewOptions(map[string]string{"threads": s})
		return count.Int("threads", 0, 0, 1<<13), count.Err()
	})
	position := func(name string, value int) int {
		return o.Int(name, value, AutoChromaPosition, 1024)
	}
	options.InputChroma = ChromaPosition{position("src_h_chr_pos", AutoChromaPosition), position("src_v_chr_pos", AutoChromaPosition)}
	options.OutputChroma = ChromaPosition{position("dst_h_chr_pos", AutoChromaPosition), position("dst_v_chr_pos", AutoChromaPosition)}
	return options
}
