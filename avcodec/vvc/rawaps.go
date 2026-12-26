// Adaptation parameters of VVC pictures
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

// Ported to Go from libavcodec/cbs_h266.h and libavcodec/cbs_h266_syntax_template.c in FFmpeg 9.1.

package vvc

import (
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avcodec/h2645"
)

// RawAPS is an adaptation parameter set. It contains tables for the filters or for the quantization.
type RawAPS struct {
	RawNALUnitHeader
	ParamsType               int
	AdaptationParameterSetID int
	ChromaPresentFlag        bool

	// Only the table with the type of the set is not nil.
	ALF         *RawALFData
	LMCS        *RawLMCSData
	ScalingList *RawScalingListData

	ExtensionFlag bool
	ExtensionData h2645.ExtensionData
}

// These are the types of adaptation parameter sets.
const (
	typeALF     = 0
	typeLMCS    = 1
	typeScaling = 2
)

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - kind: the type of the unit.
func (h *RawAPS) code(c *cbs.Coder, kind int) {
	if kind == unitPrefixAPS {
		c.Heading("Prefix Adaptation parameter set")
	} else {
		c.Heading("Suffix Adaptation parameter set")
	}
	h.RawNALUnitHeader.code(c, kind)
	c.U(3, "aps_params_type", &h.ParamsType)
	most := 31
	switch h.ParamsType {
	case typeALF, typeScaling:
		most = 7
	case typeLMCS:
		most = 3
	}
	c.Range(5, "aps_adaptation_parameter_set_id", &h.AdaptationParameterSetID, 0, most)
	c.Flag("aps_chroma_present_flag", &h.ChromaPresentFlag)
	switch h.ParamsType {
	case typeALF:
		table(c, &h.ALF).code(c, h.ChromaPresentFlag)
	case typeLMCS:
		table(c, &h.LMCS).code(c, h.ChromaPresentFlag)
	case typeScaling:
		table(c, &h.ScalingList).code(c, h.ChromaPresentFlag)
	}
	extension(c, "aps_extension_flag", &h.ExtensionFlag, &h.ExtensionData)
	h2645.TrailingBits(c)
}

// table returns the table of an adaptation parameter set. If the coder reads, the function makes an empty table.
//
// Parameters:
//   - c: the coder. It stops if it writes and there is no table.
//   - target: the table.
func table[T any](c *cbs.Coder, target **T) *T {
	if c.Reading() {
		*target = new(T)
	}
	if *target == nil {
		c.Fail("the adaptation parameter set has no table of its type")
	}
	return *target
}

// RawALFData contains the filters that the encoder adapted to the picture.
type RawALFData struct {
	LumaFilterSignalFlag   bool
	ChromaFilterSignalFlag bool
	CCCbFilterSignalFlag   bool
	CCCrFilterSignalFlag   bool

	LumaClipFlag      bool
	LumaCoeffDeltaIdx [25]int // The filter for each class of blocks.
	Luma              []RawLumaFilter
	ChromaClipFlag    bool
	Chroma            []RawChromaFilter
	CCCb, CCCr        []RawCrossFilter
}

// RawCoeff is a coefficient of a filter.
type RawCoeff struct {
	Abs     int
	Sign    bool
	ClipIdx int
}

type (
	// RawLumaFilter is a filter for the luma.
	RawLumaFilter [12]RawCoeff

	// RawChromaFilter is a filter for the chroma.
	RawChromaFilter [6]RawCoeff

	// RawCrossFilter is a filter that changes the chroma with the values of the luma.
	RawCrossFilter [7]RawCoeff
)

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - hasChroma: true if the set has elements for the chroma.
func (h *RawALFData) code(c *cbs.Coder, hasChroma bool) {
	c.Flag("alf_luma_filter_signal_flag", &h.LumaFilterSignalFlag)
	c.FlagIf(hasChroma, "alf_chroma_filter_signal_flag", &h.ChromaFilterSignalFlag, false)
	c.FlagIf(hasChroma, "alf_cc_cb_filter_signal_flag", &h.CCCbFilterSignalFlag, false)
	c.FlagIf(hasChroma, "alf_cc_cr_filter_signal_flag", &h.CCCrFilterSignalFlag, false)

	if h.LumaFilterSignalFlag {
		c.Flag("alf_luma_clip_flag", &h.LumaClipFlag)
		last := len(h.Luma) - 1
		c.UE("alf_luma_num_filters_signalled_minus1", &last, 0, len(h.LumaCoeffDeltaIdx)-1)
		if last > 0 {
			for i := range h.LumaCoeffDeltaIdx {
				c.Range(ceilLog2(last+1), "alf_luma_coeff_delta_idx", &h.LumaCoeffDeltaIdx[i], 0, last, i)
			}
		}
		for i := range cbs.Sized(c, &h.Luma, last+1) {
			codeCoefficients(c, "alf_luma_coeff_abs", "alf_luma_coeff_sign", h.Luma[i][:], i)
		}
		if h.LumaClipFlag {
			for i := range h.Luma {
				codeClips(c, "alf_luma_clip_idx", h.Luma[i][:], i)
			}
		}
	}

	if h.ChromaFilterSignalFlag {
		c.Flag("alf_chroma_clip_flag", &h.ChromaClipFlag)
		last := len(h.Chroma) - 1
		c.UE("alf_chroma_num_alt_filters_minus1", &last, 0, 7)
		for i := range cbs.Sized(c, &h.Chroma, last+1) {
			codeCoefficients(c, "alf_chroma_coeff_abs", "alf_chroma_coeff_sign", h.Chroma[i][:], i)
			if h.ChromaClipFlag {
				codeClips(c, "alf_chroma_clip_idx", h.Chroma[i][:], i)
			}
		}
	}
	if h.CCCbFilterSignalFlag {
		codeCross(c, "alf_cc_cb_filters_signalled_minus1", "alf_cc_cb_mapped_coeff_abs", "alf_cc_cb_coeff_sign", &h.CCCb)
	}
	if h.CCCrFilterSignalFlag {
		codeCross(c, "alf_cc_cr_filters_signalled_minus1", "alf_cc_cr_mapped_coeff_abs", "alf_cc_cr_coeff_sign", &h.CCCr)
	}
}

// codeCoefficients codes the coefficients of a filter for the luma or for the chroma.
//
// Parameters:
//   - c: the coder.
//   - absName, signName: the names of the elements.
//   - filter: the coefficients.
//   - i: the number of the filter.
func codeCoefficients(c *cbs.Coder, absName, signName string, filter []RawCoeff, i int) {
	for j := range filter {
		c.UE(absName, &filter[j].Abs, 0, 128, i, j)
		c.FlagIf(filter[j].Abs != 0, signName, &filter[j].Sign, false, i, j)
	}
}

// codeClips codes the limits of a filter.
//
// Parameters:
//   - c: the coder.
//   - name: the name of the elements.
//   - filter: the coefficients.
//   - i: the number of the filter.
func codeClips(c *cbs.Coder, name string, filter []RawCoeff, i int) {
	for j := range filter {
		c.U(2, name, &filter[j].ClipIdx, i, j)
	}
}

// codeCross codes the filters that change the chroma with the values of the luma.
//
// Parameters:
//   - c: the coder.
//   - countName, absName, signName: the names of the elements.
//   - filters: the filters.
func codeCross(c *cbs.Coder, countName, absName, signName string, filters *[]RawCrossFilter) {
	last := len(*filters) - 1
	c.UE(countName, &last, 0, 3)
	for i := range cbs.Sized(c, filters, last+1) {
		filter := &(*filters)[i]
		for j := range filter {
			c.U(3, absName, &filter[j].Abs, i, j)
			c.FlagIf(filter[j].Abs != 0, signName, &filter[j].Sign, false, i, j)
		}
	}
}

// RawLMCSData contains a function that changes the values of the luma, and the scale of the chroma for it.
type RawLMCSData struct {
	MinBinIdx         int
	DeltaMaxBinIdx    int
	DeltaCWPrecMinus1 int
	DeltaCW           [16]RawDelta
	DeltaCRS          RawDelta
}

// RawDelta is a difference.
type RawDelta struct {
	Abs  int
	Sign bool
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - hasChroma: true if the set has elements for the chroma.
func (h *RawLMCSData) code(c *cbs.Coder, hasChroma bool) {
	c.UE("lmcs_min_bin_idx", &h.MinBinIdx, 0, 15)
	c.UE("lmcs_delta_max_bin_idx", &h.DeltaMaxBinIdx, 0, 15)
	c.UE("lmcs_delta_cw_prec_minus1", &h.DeltaCWPrecMinus1, 0, 14)
	last := 15 - h.DeltaMaxBinIdx
	if last < h.MinBinIdx {
		c.Fail("the function for the luma has no parts")
	}
	for i := h.MinBinIdx; i <= last; i++ {
		d := &h.DeltaCW[i]
		c.U(h.DeltaCWPrecMinus1+1, "lmcs_delta_abs_cw", &d.Abs, i)
		c.FlagIf(d.Abs > 0, "lmcs_delta_sign_cw_flag", &d.Sign, false, i)
	}
	if hasChroma {
		c.U(3, "lmcs_delta_abs_crs", &h.DeltaCRS.Abs)
		c.FlagIf(h.DeltaCRS.Abs > 0, "lmcs_delta_sign_crs_flag", &h.DeltaCRS.Sign, false)
	}
}

const (
	scalingLists  = 28
	firstScaling4 = 2  // The first list for blocks with a side of 4. The lists before it are for a side of 2.
	firstScaling8 = 8  // The first list for blocks with a side of 8.
	firstWithDC   = 14 // The first list that has a different value for the first coefficient.
	firstWide     = 26 // The lists for a side of 64. They do not have the coefficients for the high frequencies.
)

// RawScalingListData contains the factors for the quantization of each coefficient.
type RawScalingListData [scalingLists]RawScalingList

// RawScalingList contains the factors for one size of blocks.
type RawScalingList struct {
	CopyModeFlag, PredModeFlag bool // The list is a copy of a previous list, or it is a change of a previous list.
	PredIDDelta                int
	DCCoef                     int
	DeltaCoef                  []int
}

// highFrequencies tells for each coefficient of a block with a side of 8 if the two frequencies are high.
var highFrequencies = func() (high [64]bool) {
	i := 0
	for diagonal := range 15 {
		for x := max(0, diagonal-7); x <= min(diagonal, 7); x++ {
			high[i] = x >= 4 && diagonal-x >= 4
			i++
		}
	}
	return high
}()

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - hasChroma: true if the set has elements for the chroma.
func (h *RawScalingListData) code(c *cbs.Coder, hasChroma bool) {
	for i := range h {
		l := &h[i]
		isLuma := i%3 == 2 || i == scalingLists-1
		present := hasChroma || isLuma
		c.FlagIf(present, "scaling_list_copy_mode_flag", &l.CopyModeFlag, true, i)
		c.FlagIf(present && !l.CopyModeFlag, "scaling_list_pred_mode_flag", &l.PredModeFlag, false, i)
		if !present {
			continue
		}
		first, side := 0, 2
		switch {
		case i >= firstScaling8:
			first, side = firstScaling8, 8
		case i >= firstScaling4:
			first, side = firstScaling4, 4
		}
		if (l.CopyModeFlag || l.PredModeFlag) && i != first {
			c.UE("scaling_list_pred_id_delta", &l.PredIDDelta, 0, i-first, i)
		}
		if l.CopyModeFlag {
			continue
		}
		if i >= firstWithDC {
			c.SE("scaling_list_dc_coef", &l.DCCoef, -128, 127, i-firstWithDC)
		}
		for j := range cbs.Sized(c, &l.DeltaCoef, side*side) {
			if i < firstWide || !highFrequencies[j] {
				c.SE("scaling_list_delta_coef", &l.DeltaCoef[j], -128, 127, i, j)
			}
		}
	}
}
