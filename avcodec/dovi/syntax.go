// The syntax of the metadata of Dolby Vision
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

// Ported to Go from libavcodec/dovi_rpudec.c and libavcodec/dovi_rpuenc.c in FFmpeg 9.1.

package dovi

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the values of the field CoefficientType in a [Header].
const (
	coefficientFixed = 0
	coefficientFloat = 1
)

const (
	usualType = 2  // The only type of an RPU that the program knows.
	mostShort = 30 // The largest number that FFmpeg reads for many elements with an Exp-Golomb code.
	mostID    = 15
)

// parts tells which parts an RPU has, and which parts are the same as before.
type parts struct {
	hasColor    bool // There are a [Color] and blocks.
	sameMapping bool // The RPU uses an earlier [Mapping].
	sameColor   bool // The matrices and the static blocks are the same as before.
}

// align goes to the start of a byte.
//
// Parameters:
//   - c: the coder.
func align(c *cbs.Coder) {
	bits := -c.Position() & 7
	if c.Reading() {
		c.ReadBits(bits, "alignment")
	} else {
		c.WriteBits(bits, 0)
	}
}

// code codes the header and the flags for the parts.
//
// Parameters:
//   - c: the coder.
//   - p: the parts of the RPU.
func (h *Header) code(c *cbs.Coder, p *parts) {
	const mostFormat = 0xFF // Other formats do not have the depths of the samples.
	c.Range(11, "rpu_format", &h.Format, 0, mostFormat)
	c.U(4, "vdr_rpu_profile", &h.Profile)
	c.U(4, "vdr_rpu_level", &h.Level)
	c.Fixed(1, "vdr_seq_info_present_flag", 1)
	c.Flag("chroma_resampling_explicit_filter_flag", &h.ChromaResamplingExplicit)
	c.Range(2, "coefficient_data_type", &h.CoefficientType, coefficientFixed, coefficientFloat)
	if h.CoefficientType == coefficientFixed {
		c.UE("coefficient_log2_denom", &h.CoefficientBits, 13, 32)
	} else {
		h.CoefficientBits = 32 // This is the largest precision.
	}
	c.U(2, "vdr_rpu_normalized_idc", &h.NormalizedIDC)
	c.Flag("bl_video_full_range_flag", &h.FullRange)
	base, depth := h.BaseDepth-8, h.Depth-8
	enhancement := h.ExtendedMapping<<8 | h.EnhancementDepth - 8
	c.UE("bl_bit_depth_minus8", &base, 0, 8)
	c.UE("el_bit_depth_minus8", &enhancement, 0, math.MaxUint16)
	c.Check("el_bit_depth_minus8", enhancement&0xFF, 0, 8)
	c.UE("vdr_bit_depth_minus8", &depth, 0, 8)
	h.BaseDepth, h.EnhancementDepth, h.Depth, h.ExtendedMapping = base+8, enhancement&0xFF+8, depth+8, enhancement>>8
	c.Flag("spatial_resampling_filter_flag", &h.SpatialResampling)
	c.Fixed(2, "dm_compression", 0) // Devices do not support other values.
	c.Flag("dm_compression", &p.sameColor)
	c.Flag("el_spatial_resampling_filter_flag", &h.EnhancementSpatialResampling)
	c.Flag("disable_residual_flag", &h.NoResidual)
	c.Flag("vdr_dm_metadata_present_flag", &p.hasColor)
	c.Flag("use_prev_vdr_rpu_flag", &p.sameMapping)
	if p.sameColor && !p.hasColor {
		c.Fail("the RPU uses the colors of an earlier RPU, but it has no colors")
	}
}

// coefficient codes a coefficient of a function.
//
// Parameters:
//   - c: the coder.
//   - name: the name of the element.
//   - v: the coefficient.
//   - signed: true if the coefficient can be negative.
func (h *Header) coefficient(c *cbs.Coder, name string, v *int64, signed bool) {
	const mostWritten = 0x7FFF // FFmpeg does not write larger integer parts.
	scale := float32(int64(1) << uint(h.CoefficientBits))
	integer := int(*v >> uint(h.CoefficientBits))
	if c.Writing() {
		if signed {
			c.Check(name, integer, -mostWritten, mostWritten)
		} else {
			c.Check(name, integer, 0, 2*mostWritten)
		}
	}
	if h.CoefficientType == coefficientFloat {
		code := int(math.Float32bits(float32(*v) / scale))
		c.U(32, name, &code)
		if c.Reading() {
			*v = int64(math.Float32frombits(uint32(code)) * scale)
		}
		return
	}
	if signed {
		c.SE(name, &integer, math.MinInt32, math.MaxInt32)
	} else {
		c.UE(name, &integer, 0, cbs.MaxUE)
	}
	fraction := int(*v & (1<<uint(h.CoefficientBits) - 1))
	c.U(h.CoefficientBits, name, &fraction)
	*v = int64(integer)<<uint(h.CoefficientBits) | int64(fraction)
}

// pivots codes a list of increasing numbers.
//
// Parameters:
//   - c: the coder.
//   - name: the name of the elements.
//   - list: the numbers.
func (h *Header) pivots(c *cbs.Coder, name string, list []int) {
	last := 0
	for i := range list {
		difference := list[i] - last
		c.U(h.BaseDepth, name, &difference)
		last += difference
		list[i] = min(last, math.MaxUint16)
	}
}

// code codes the functions.
//
// Parameters:
//   - c: the coder.
//   - h: the header of the RPU.
func (m *Mapping) code(c *cbs.Coder, h *Header) {
	c.UE("mapping_color_space", &m.ColorSpace, 0, mostShort)
	c.UE("mapping_chroma_format_idc", &m.ChromaFormat, 0, mostShort)
	for i := range m.Curves {
		curve := &m.Curves[i]
		count := curve.PivotCount - 2
		c.UE("num_pivots_minus2", &count, 0, mostPieces-1)
		curve.PivotCount = count + 2
		h.pivots(c, "pred_pivot_value", curve.Pivots[:curve.PivotCount])
	}
	if c.Reading() {
		m.EnhancementMethod = EnhancementNone
		if !h.NoResidual {
			m.EnhancementMethod = EnhancementDeadzone
		}
	}
	hasEnhancement := m.EnhancementMethod != EnhancementNone
	if hasEnhancement {
		c.Range(3, "nlq_method_idc", &m.EnhancementMethod, EnhancementDeadzone, EnhancementDeadzone)
		h.pivots(c, "nlq_pred_pivot_value", m.EnhancementPivots[:])
	}
	for _, partitions := range []struct {
		name  string
		count *int
	}{{"num_x_partitions_minus1", &m.HorizontalPartitions}, {"num_y_partitions_minus1", &m.VerticalPartitions}} {
		less := *partitions.count - 1
		c.UE(partitions.name, &less, 0, math.MaxUint16-1)
		*partitions.count = less + 1
	}
	for i := range m.Curves {
		for j := range m.Curves[i].PivotCount - 1 {
			m.Curves[i].Pieces[j].code(c, h)
		}
	}
	if !hasEnhancement {
		return
	}
	for i := range m.Enhancements {
		e := &m.Enhancements[i]
		c.U(h.EnhancementDepth, "nlq_offset", &e.Offset)
		h.coefficient(c, "vdr_in_max", &e.Most, false)
		h.coefficient(c, "linear_deadzone_slope", &e.Slope, false)
		h.coefficient(c, "linear_deadzone_threshold", &e.Threshold, false)
	}
}

// code codes one part of a curve.
//
// Parameters:
//   - c: the coder.
//   - h: the header of the RPU.
func (p *Piece) code(c *cbs.Coder, h *Header) {
	c.UE("mapping_idc", &p.Method, MethodPolynomial, MethodRegression)
	if p.Method == MethodPolynomial {
		order := p.PolynomialOrder - 1
		c.UE("poly_order_minus1", &order, 0, 1)
		if p.PolynomialOrder = order + 1; order == 0 {
			c.Fixed(1, "linear_interp_flag", 0) // There is no description of a different value.
		}
		for i := range p.PolynomialOrder + 1 {
			h.coefficient(c, "poly_coef", &p.Polynomial[i], true)
		}
		return
	}
	order := p.RegressionOrder - 1
	c.Range(2, "mmr_order_minus1", &order, 0, mostOrders-1)
	p.RegressionOrder = order + 1
	h.coefficient(c, "mmr_constant", &p.Constant, true)
	for i := range p.RegressionOrder {
		for j := range p.Regression[i] {
			h.coefficient(c, "mmr_coef", &p.Regression[i][j], true)
		}
	}
}

// code codes the description of the colors.
//
// Parameters:
//   - c: the coder.
//   - offsetScale: the denominator of the offsets.
//   - same: true if the matrices do not change.
func (o *Color) code(c *cbs.Coder, offsetScale int, same bool) {
	current := o.ID
	c.UE("affected_dm_metadata_id", &o.ID, 0, mostID)
	c.UE("current_dm_metadata_id", &current, 0, mostID)
	if current != o.ID {
		c.Fail("the numbers of the affected metadata and of the current metadata are different")
	}
	c.UE("scene_refresh_flag", &o.SceneRefresh, 0, mostShort)
	if same {
		return
	}
	// fraction codes a number with a constant denominator.
	fraction := func(bits int, name string, v *avutil.Rational, denominator int) {
		n := v.Num
		if v.Den != denominator && v.Den != 0 {
			n = int(avutil.Rescale(int64(n), int64(denominator), int64(v.Den), avutil.RoundNearest))
		}
		if bits == 32 {
			c.U(bits, name, &n)
		} else {
			c.S(bits, name, &n)
		}
		*v = avutil.Rational{Num: n, Den: denominator}
	}
	for i := range o.ToRGB {
		fraction(16, "ycc_to_rgb_coef", &o.ToRGB[i], 1<<13)
	}
	for i := range o.Offset {
		fraction(32, "ycc_to_rgb_offset", &o.Offset[i], offsetScale)
	}
	for i := range o.ToLMS {
		fraction(16, "rgb_to_lms_coef", &o.ToLMS[i], 1<<14)
	}
	c.U(16, "signal_eotf", &o.Transfer)
	c.U(16, "signal_eotf_param0", &o.TransferParameters[0])
	c.U(16, "signal_eotf_param1", &o.TransferParameters[1])
	c.U(32, "signal_eotf_param2", &o.TransferParameters[2])
	c.Range(5, "signal_bit_depth", &o.Depth, 8, 16)
	c.U(2, "signal_color_space", &o.Space)
	c.U(2, "signal_chroma_format", &o.ChromaFormat)
	c.U(2, "signal_full_range_flag", &o.Range)
	c.U(12, "source_min_pq", &o.MinPQ)
	c.U(12, "source_max_pq", &o.MaxPQ)
	c.U(10, "source_diagonal", &o.Diagonal)
}

// brightness codes several elements that have 12 bits.
//
// Parameters:
//   - c: the coder.
//   - name: the name of the elements.
//   - values: the elements.
func brightness(c *cbs.Coder, name string, values ...*int) {
	for i, v := range values {
		c.U(12, name, v, i)
	}
}

// code codes the positions of the colors.
//
// Parameters:
//   - c: the coder.
func (p *Primaries) code(c *cbs.Coder) {
	for i := range p {
		c.S(16, "primary_x", &p[i].X, i)
		c.S(16, "primary_y", &p[i].Y, i)
	}
}

// blockVersion returns the list that contains a block: 1 or 2. It is 0 if the program does not know the block.
//
// Parameters:
//   - b: the block.
func blockVersion(b Block) int {
	switch b.(type) {
	case *Level1, *Level2, *Level4, *Level5, *Level6, *Level255:
		return 1
	case *Level3, *Level8, *Level9, *Level10, *Level11, *Level254:
		return 2
	}
	return 0
}

// The sizes of the blocks that can have some of their elements.
const (
	smallLevel8, contrastLevel8, clipLevel8, saturationLevel8, hueLevel8 = 10, 12, 13, 19, 25

	smallLevel9, fullLevel9   = 1, 17
	smallLevel10, fullLevel10 = 5, 21
)

// blockSize returns the smallest number of bytes for a block.
//
// Parameters:
//   - b: the block.
func blockSize(b Block) int {
	switch b := b.(type) {
	case *Level1, *Level3:
		return 5
	case *Level2:
		return 11
	case *Level4:
		return 3
	case *Level5:
		return 7
	case *Level6:
		return 8
	case *Level8:
		switch {
		case b.HueVector != [6]int{}:
			return hueLevel8
		case b.SaturationVector != [6]int{}:
			return saturationLevel8
		case b.Clip != 0:
			return clipLevel8
		case b.Contrast != 0:
			return contrastLevel8
		}
		return smallLevel8
	case *Level9:
		if b.Colors != (Primaries{}) {
			return fullLevel9
		}
		return smallLevel9
	case *Level10:
		if b.Colors != (Primaries{}) {
			return fullLevel10
		}
		return smallLevel10
	case *Level11:
		return 4
	case *Level254:
		return 2
	case *Level255:
		return 6
	}
	return 0
}

// codeBlock codes the elements of a block.
//
// Parameters:
//   - c: the coder.
//   - b: the block.
//   - size: the number of bytes. Some elements are only in large blocks.
func codeBlock(c *cbs.Coder, b Block, size int) {
	const names = "ext_metadata_block"
	switch b := b.(type) {
	case *Level1:
		brightness(c, names, &b.Min, &b.Max, &b.Average)
	case *Level2:
		brightness(c, names, &b.TargetMax, &b.Slope, &b.Offset, &b.Power, &b.ChromaWeight, &b.Saturation)
		c.SignedRange(13, "ms_weight", &b.Weight, -1, 4095)
	case *Level3:
		brightness(c, names, &b.Min, &b.Max, &b.Average)
	case *Level4:
		brightness(c, names, &b.Anchor, &b.Power)
	case *Level5:
		for _, v := range []*int{&b.Left, &b.Right, &b.Top, &b.Bottom} {
			c.U(13, "active_area_offset", v)
		}
	case *Level6:
		for _, v := range []*int{&b.Max, &b.Min, &b.MaxContentLight, &b.MaxAverageLight} {
			c.U(16, names, v)
		}
	case *Level8:
		c.U(8, "target_display_index", &b.Display)
		brightness(c, names, &b.Slope, &b.Offset, &b.Power, &b.ChromaWeight, &b.Saturation, &b.Weight)
		if size >= contrastLevel8 {
			brightness(c, "target_mid_contrast", &b.Contrast)
		}
		if size >= clipLevel8 {
			brightness(c, "clip_trim", &b.Clip)
		}
		if size >= saturationLevel8 {
			for i := range b.SaturationVector {
				c.U(8, "saturation_vector_field", &b.SaturationVector[i], i)
			}
		}
		if size >= hueLevel8 {
			for i := range b.HueVector {
				c.U(8, "hue_vector_field", &b.HueVector[i], i)
			}
		}
	case *Level9:
		c.U(8, "source_primary_index", &b.Index)
		if size >= fullLevel9 {
			b.Colors.code(c)
		}
	case *Level10:
		c.U(8, "target_display_index", &b.Display)
		brightness(c, names, &b.Max, &b.Min)
		c.U(8, "target_primary_index", &b.Index)
		if size >= fullLevel10 {
			b.Colors.code(c)
		}
	case *Level11:
		c.U(8, "content_type", &b.Content)
		c.U(4, "whitepoint", &b.WhitePoint)
		c.Flag("reference_mode_flag", &b.IsReference)
	case *Level254:
		c.U(8, "dm_mode", &b.Mode)
		c.U(8, "dm_version_index", &b.Version)
	case *Level255:
		c.U(8, "dm_run_mode", &b.Mode)
		c.U(8, "dm_run_version", &b.Version)
		for i := range b.Debug {
			c.U(8, "dm_debug", &b.Debug[i], i)
		}
	}
}
