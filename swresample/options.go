// audio resampling options
// Copyright (C) 2011-2013 Michael Niedermayer (michaelni@gmx.at)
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

// Ported to Go from libswresample/options.c in FFmpeg 9.1.

package swresample

import (
	"math"
	"strings"

	"github.com/ffmpeg-go/ffmpeg/avutil"
)

// FilterType selects the window of the resampling filter.
type FilterType int

const (
	FilterCubic FilterType = iota
	FilterBlackmanNuttall
	FilterKaiser
)

// DitherMethod selects the noise that hides the errors of rounding.
type DitherMethod int

const (
	DitherNone DitherMethod = iota
	DitherRectangular
	DitherTriangular
	DitherTriangularHighPass
)

// These methods also move the noise to frequencies that are difficult to hear.
const (
	noiseShaping DitherMethod = 64 + iota
	DitherLipshitz
	DitherFWeighted
	DitherModifiedEWeighted
	DitherImprovedEWeighted
	DitherShibata
	DitherLowShibata
	DitherHighShibata
)

// MatrixEncoding selects a method that puts surround channels in a stereo signal.
type MatrixEncoding int

const (
	MatrixEncodingNone MatrixEncoding = iota
	MatrixEncodingDolby
	MatrixEncodingDPLII
)

// Options controls a [Context]. [DefaultOptions] gives the usual values.
type Options struct {
	// InternalFormat is the format for the calculations. If it is SampleNone, the input and output formats
	// select it.
	InternalFormat avutil.SampleFormat
	ForceResample  bool // Use the resampling filter also if the rates are equal.

	// These options are for the channels.
	CenterMixLevel   float32
	SurroundMixLevel float32
	LFEMixLevel      float32
	Volume           float32 // The gain. The negative of a gain also stops the usual protection from clipping.
	MaxValue         float32 // The largest permitted sum of the gains for one channel, or zero.
	MatrixEncoding   MatrixEncoding
	Matrix           [][]float64 // The gain for each output and input channel. If nil, the layouts give it.

	// These options are for the resampling filter.
	FilterSize    int  // The length of the filter for an increase of the rate.
	PhaseShift    int  // The base-2 logarithm of the largest number of phases.
	Linear        bool // Interpolate between the phases if the position is not exact.
	ExactRational bool // Use a number of phases that agrees with the rates, if it is not too large.
	Cutoff        float64
	FilterType    FilterType
	KaiserBeta    float64

	// These options are for the dither.
	DitherMethod     DitherMethod
	DitherScale      float32
	OutputSampleBits int // The number of bits that the output uses, or zero for all bits.

	// These options change the samples so that they agree with the timestamps. All times are in seconds.
	Async                float32
	MinCompensation      float32
	MinHardCompensation  float32
	CompensationDuration float32
	MaxSoftCompensation  float32
	FirstPTS             int64 // The expected first timestamp in samples, or avutil.NoTimestamp.
}

// OptionNames lists the names that [ParseOptions] reads.
var OptionNames = strings.Fields("tsf internal_sample_fmt clev center_mix_level slev surround_mix_level lfe_mix_level " +
	"rmvol rematrix_volume rematrix_maxval flags swr_flags dither_scale dither_method filter_size phase_shift " +
	"linear_interp exact_rational cutoff resample_cutoff resampler min_comp min_hard_comp comp_duration " +
	"max_soft_comp async first_pts matrix_encoding filter_type kaiser_beta output_sample_bits")

// DefaultOptions returns the options that FFmpeg uses if the user gives none.
func DefaultOptions() Options { return ParseOptions(avutil.NewOptions(nil)) }

// ParseOptions reads the options of the resampler.
//
// Parameters:
//   - o: the texts of the options. Use its method Err to find errors.
func ParseOptions(o *avutil.Options) Options {
	// number reads an option that has two names.
	number := func(first, second string, value, low, high float64) float32 {
		return float32(o.Float(second, o.Float(first, value, low, high), low, high))
	}
	format := avutil.SampleNone
	for _, name := range []string{"tsf", "internal_sample_fmt"} {
		format = avutil.Option(o, name, format, avutil.ParseSampleFormat)
	}
	flags := 0
	for _, name := range []string{"flags", "swr_flags"} {
		flags = avutil.Choice(o, name, flags, map[string]int{"0": 0, "res": 1, "+res": 1})
	}
	avutil.Choice(o, "resampler", 0, map[string]int{"swr": 0})
	return Options{
		InternalFormat: format,
		ForceResample:  flags != 0,

		CenterMixLevel:   number("clev", "center_mix_level", math.Sqrt2/2, -32, 32),
		SurroundMixLevel: number("slev", "surround_mix_level", math.Sqrt2/2, -32, 32),
		LFEMixLevel:      float32(o.Float("lfe_mix_level", 0, -32, 32)),
		Volume:           number("rmvol", "rematrix_volume", 1, -1000, 1000),
		MaxValue:         float32(o.Float("rematrix_maxval", 0, 0, 1000)),
		MatrixEncoding: avutil.Choice(o, "matrix_encoding", MatrixEncodingNone, map[string]MatrixEncoding{
			"none": MatrixEncodingNone, "dolby": MatrixEncodingDolby, "dplii": MatrixEncodingDPLII,
		}),

		FilterSize:    o.Int("filter_size", 32, 0, math.MaxInt32),
		PhaseShift:    o.Int("phase_shift", 10, 0, 24),
		Linear:        o.Bool("linear_interp", true),
		ExactRational: o.Bool("exact_rational", true),
		Cutoff:        o.Float("resample_cutoff", o.Float("cutoff", 0, 0, 1), 0, 1),
		FilterType: avutil.Choice(o, "filter_type", FilterKaiser, map[string]FilterType{
			"cubic": FilterCubic, "blackman_nuttall": FilterBlackmanNuttall, "kaiser": FilterKaiser,
		}),
		KaiserBeta: o.Float("kaiser_beta", 9, 2, 16),

		DitherMethod: avutil.Choice(o, "dither_method", DitherNone, map[string]DitherMethod{
			"0": DitherNone, "rectangular": DitherRectangular, "triangular": DitherTriangular,
			"triangular_hp": DitherTriangularHighPass, "lipshitz": DitherLipshitz, "shibata": DitherShibata,
			"low_shibata": DitherLowShibata, "high_shibata": DitherHighShibata, "f_weighted": DitherFWeighted,
			"modified_e_weighted": DitherModifiedEWeighted, "improved_e_weighted": DitherImprovedEWeighted,
		}),
		DitherScale:      float32(o.Float("dither_scale", 1, 0, math.MaxInt32)),
		OutputSampleBits: o.Int("output_sample_bits", 0, 0, 64),

		Async:                float32(o.Float("async", 0, math.MinInt32, math.MaxInt32)),
		MinCompensation:      float32(o.Float("min_comp", math.MaxFloat32, 0, math.MaxFloat32)),
		MinHardCompensation:  float32(o.Float("min_hard_comp", 0.1, 0, math.MaxInt32)),
		CompensationDuration: float32(o.Float("comp_duration", 1, 0, math.MaxInt32)),
		MaxSoftCompensation:  float32(o.Float("max_soft_comp", 0, math.MinInt32, math.MaxInt32)),
		FirstPTS:             int64(o.Int("first_pts", avutil.NoTimestamp, math.MinInt64, math.MaxInt64)),
	}
}
