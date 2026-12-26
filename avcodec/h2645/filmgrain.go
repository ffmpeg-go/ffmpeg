// Syntax of the film grain messages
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

// Ported to Go from libavcodec/cbs_sei.h and libavcodec/cbs_sei_syntax_template.c, libavcodec/cbs_h264_syntax_template.c and
// libavcodec/cbs_h265_syntax_template.c in FFmpeg 9.1.

package h2645

import (
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
)

// RawFilmGrain contains the film grain. A decoder adds it to the pictures. All codecs have the same elements, but the last
// one is different.
type RawFilmGrain struct {
	CancelFlag                           bool
	ModelID                              int
	SeparateColourDescriptionPresentFlag bool
	Format                               GrainFormat
	BlendingModeID                       int
	Log2ScaleFactor                      int
	Components                           [3]RawGrainComponent
	RepetitionPeriod                     int  // Only H.264 has it.
	PersistenceFlag                      bool // The other codecs have it.
}

// RawGrainComponent contains the grain of one component of the picture.
type RawGrainComponent struct {
	PresentFlag                 bool
	NumIntensityIntervalsMinus1 int
	NumModelValuesMinus1        int
	Intervals                   []RawGrainInterval
}

// RawGrainInterval contains the grain for a range of intensities.
type RawGrainInterval struct {
	LowerBound, UpperBound int
	ModelValues            [6]int
}

// GrainFormat contains the format of the pictures for the film grain.
type GrainFormat struct {
	BitDepthLumaMinus8, BitDepthChromaMinus8                     int
	FullRangeFlag                                                bool
	ColourPrimaries, TransferCharacteristics, MatrixCoefficients int
}

// grainNames contains the names of the elements. The specifications of the codecs have different names.
type grainNames struct {
	cancel, model, separate, lumaDepth, chromaDepth, fullRange, primaries, transfer, matrix, blending, scale, present string
	intervals, values, lower, upper, value                                                                            string
}

// commonGrainNames contains the names in the specifications of H.264 and HEVC. The name of the matrix is that of HEVC.
var commonGrainNames = grainNames{
	cancel: "film_grain_characteristics_cancel_flag", model: "film_grain_model_id",
	separate:  "separate_colour_description_present_flag",
	lumaDepth: "film_grain_bit_depth_luma_minus8", chromaDepth: "film_grain_bit_depth_chroma_minus8",
	fullRange: "film_grain_full_range_flag", primaries: "film_grain_colour_primaries",
	transfer: "film_grain_transfer_characteristics", matrix: "film_grain_matrix_coeffs",
	blending: "blending_mode_id", scale: "log2_scale_factor", present: "comp_model_present_flag",
	intervals: "num_intensity_intervals_minus1", values: "num_model_values_minus1",
	lower: "intensity_interval_lower_bound", upper: "intensity_interval_upper_bound", value: "comp_model_value",
}

// vvcGrainNames contains the names in the specification of VVC.
var vvcGrainNames = grainNames{
	cancel: "fg_characteristics_cancel_flag", model: "fg_model_id", separate: "fg_separate_colour_description_present_flag",
	lumaDepth: "fg_bit_depth_luma_minus8", chromaDepth: "fg_bit_depth_chroma_minus8",
	fullRange: "fg_full_range_flag", primaries: "fg_colour_primaries",
	transfer: "fg_transfer_characteristics", matrix: "fg_matrix_coeffs",
	blending: "fg_blending_mode_id", scale: "fg_log2_scale_factor", present: "fg_comp_model_present_flag",
	intervals: "fg_num_intensity_intervals_minus1", values: "fg_num_model_values_minus1",
	lower: "fg_intensity_interval_lower_bound", upper: "fg_intensity_interval_upper_bound", value: "fg_comp_model_value",
}

// filmGrain codes the film grain of VVC.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func filmGrain(c *cbs.Coder, h *RawFilmGrain) {
	h.code(c, &vvcGrainNames, nil)
	if !h.CancelFlag {
		c.Flag("fg_characteristics_persistence_flag", &h.PersistenceFlag)
	}
}

// CodeH264 codes the film grain of H.264.
//
// Parameters:
//   - c: the coder.
//   - format: returns the format of the pictures in the stream.
func (h *RawFilmGrain) CodeH264(c *cbs.Coder, format func() GrainFormat) {
	names := commonGrainNames
	names.matrix = "film_grain_matrix_coefficients"
	h.code(c, &names, format)
	if !h.CancelFlag {
		c.UE("film_grain_characteristics_repetition_period", &h.RepetitionPeriod, 0, 16384)
	}
}

// CodeHEVC codes the film grain of HEVC.
//
// Parameters:
//   - c, format: refer to [RawFilmGrain.CodeH264].
func (h *RawFilmGrain) CodeHEVC(c *cbs.Coder, format func() GrainFormat) {
	h.code(c, &commonGrainNames, format)
	if !h.CancelFlag {
		c.Flag("film_grain_characteristics_persistence_flag", &h.PersistenceFlag)
	}
}

// code codes all elements before the last one.
//
// Parameters:
//   - c: the coder.
//   - names: the names of the elements.
//   - format: returns the format of the pictures in the stream. It is nil if the format is not known.
func (h *RawFilmGrain) code(c *cbs.Coder, names *grainNames, format func() GrainFormat) {
	c.Heading("Film Grain Characteristics")
	c.Flag(names.cancel, &h.CancelFlag)
	if h.CancelFlag {
		return
	}
	c.Range(2, names.model, &h.ModelID, 0, 1)
	c.Flag(names.separate, &h.SeparateColourDescriptionPresentFlag)
	switch f := &h.Format; {
	case h.SeparateColourDescriptionPresentFlag:
		c.U(3, names.lumaDepth, &f.BitDepthLumaMinus8)
		c.U(3, names.chromaDepth, &f.BitDepthChromaMinus8)
		c.Flag(names.fullRange, &f.FullRangeFlag)
		c.U(8, names.primaries, &f.ColourPrimaries)
		c.U(8, names.transfer, &f.TransferCharacteristics)
		c.U(8, names.matrix, &f.MatrixCoefficients)
	case format != nil:
		c.Infer("the format of the film grain", f, format())
	}
	c.Range(2, names.blending, &h.BlendingModeID, 0, 1)
	c.U(4, names.scale, &h.Log2ScaleFactor)
	for i := range h.Components {
		c.Flag(names.present, &h.Components[i].PresentFlag, i)
	}
	for i := range h.Components {
		if component := &h.Components[i]; component.PresentFlag {
			depth := h.Format.BitDepthChromaMinus8 + 8
			if i == 0 {
				depth = h.Format.BitDepthLumaMinus8 + 8
			}
			// The values of the model 1 are signed.
			component.code(c, names, i, -h.ModelID<<uint(depth-1), 1<<uint(depth)-1-h.ModelID<<uint(depth-1))
		}
	}
}

// code codes the grain of a component.
//
// Parameters:
//   - c: the coder.
//   - names: the names of the elements.
//   - index: the index of the component.
//   - low, high: the limits of the values of the model.
func (h *RawGrainComponent) code(c *cbs.Coder, names *grainNames, index, low, high int) {
	c.U(8, names.intervals, &h.NumIntensityIntervalsMinus1, index)
	c.Range(3, names.values, &h.NumModelValuesMinus1, 0, 5, index)
	if c.Reading() {
		h.Intervals = make([]RawGrainInterval, h.NumIntensityIntervalsMinus1+1)
	}
	for i := range h.Intervals {
		interval := &h.Intervals[i]
		c.U(8, names.lower, &interval.LowerBound, index, i)
		c.U(8, names.upper, &interval.UpperBound, index, i)
		for j := range h.NumModelValuesMinus1 + 1 {
			c.SE(names.value, &interval.ModelValues[j], low, high, index, i, j)
		}
	}
}
