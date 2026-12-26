// Description of the metadata of Dolby Vision
// Copyright (c) 2011 Stefano Sabatini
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

// Ported to Go from libavfilter/vf_showinfo.c in FFmpeg 9.1.

package dovi

import (
	"fmt"
	"strings"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// describer collects the parts of a description.
type describer struct{ strings.Builder }

// field adds the name and the value of a field. The value of a Boolean field is 0 or 1.
//
// Parameters:
//   - name: the name.
//   - value: the value.
func (d *describer) field(name string, value any) {
	if v, ok := value.(bool); ok {
		value = 0
		if v {
			value = 1
		}
	}
	fmt.Fprintf(d, "%s=%v; ", name, value)
}

// each adds a list.
//
// Parameters:
//   - name: the name.
//   - count: the number of elements.
//   - text: returns the text of an element.
func (d *describer) each(name string, count int, text func(i int) string) {
	d.WriteString(name + "={ ")
	for i := range count {
		d.WriteString(text(i) + " ")
	}
	d.WriteString("}; ")
}

// numbers adds a list of rational numbers.
//
// Parameters:
//   - name: the name.
//   - values: the numbers.
func (d *describer) numbers(name string, values []avutil.Rational) {
	d.each(name, len(values), func(i int) string { return avutil.Format("%f", values[i].Float()) })
}

// endLine replaces the separator after the last field with a new line.
func (d *describer) endLine() {
	text := strings.TrimSuffix(d.String(), "; ")
	d.Reset()
	d.WriteString(text + "\n")
}

// Describe implements [avutil.FrameDescriber].
func (m *Metadata) Describe(*avutil.Frame, avutil.DescribeOptions) string {
	var d describer
	d.header(&m.Header)
	d.mapping(&m.Mapping)
	d.color(&m.Color)
	return d.String()
}

// header adds the description of a [Header].
func (d *describer) header(h *Header) {
	d.WriteString("    ")
	d.field("rpu_type", h.Type)
	d.field("rpu_format", h.Format)
	d.field("vdr_rpu_profile", h.Profile)
	d.field("vdr_rpu_level", h.Level)
	d.field("chroma_resampling_explicit_filter_flag", h.ChromaResamplingExplicit)
	d.field("coef_data_type", h.CoefficientType)
	d.field("coef_log2_denom", h.CoefficientBits)
	d.field("vdr_rpu_normalized_idc", h.NormalizedIDC)
	d.field("bl_video_full_range_flag", h.FullRange)
	d.field("bl_bit_depth", h.BaseDepth)
	d.field("el_bit_depth", h.EnhancementDepth)
	d.field("vdr_bit_depth", h.Depth)
	d.field("spatial_resampling_filter_flag", h.SpatialResampling)
	d.field("el_spatial_resampling_filter_flag", h.EnhancementSpatialResampling)
	d.field("disable_residual_flag", h.NoResidual)
	d.endLine()
}

// mapping adds the description of a [Mapping].
func (d *describer) mapping(m *Mapping) {
	d.WriteString("    data mapping: ")
	d.field("vdr_rpu_id", m.ID)
	d.field("mapping_color_space", m.ColorSpace)
	d.field("mapping_chroma_format_idc", m.ChromaFormat)
	d.field("nlq_method_idc", m.EnhancementMethod)
	d.field("num_x_partitions", m.HorizontalPartitions)
	d.field("num_y_partitions", m.VerticalPartitions)
	d.endLine()
	for c := range m.Curves {
		fmt.Fprintf(d, "      channel %d: ", c)
		d.curve(&m.Curves[c])
		e := &m.Enhancements[c]
		d.field("nlq_offset", e.Offset)
		d.field("vdr_in_max", e.Most)
		if m.EnhancementMethod == EnhancementDeadzone {
			d.field("linear_deadzone_slope", e.Slope)
			d.field("linear_deadzone_threshold", e.Threshold)
			d.endLine()
		}
	}
}

// curve adds the description of a [Curve].
func (d *describer) curve(c *Curve) {
	pieces := func(name string, text func(p *Piece) string) {
		d.each(name, max(c.PivotCount-1, 0), func(i int) string { return text(&c.Pieces[i]) })
	}
	d.each("pivots", c.PivotCount, func(i int) string { return fmt.Sprint(c.Pivots[i]) })
	pieces("mapping_idc", func(p *Piece) string { return fmt.Sprint(p.Method) })
	pieces("poly_order", func(p *Piece) string { return fmt.Sprint(p.PolynomialOrder) })
	pieces("poly_coef", func(p *Piece) string {
		return fmt.Sprintf("{%d, %d, %d}", p.Polynomial[0], p.Polynomial[1], p.Polynomial[2])
	})
	pieces("mmr_order", func(p *Piece) string { return fmt.Sprint(p.RegressionOrder) })
	pieces("mmr_constant", func(p *Piece) string { return fmt.Sprint(p.Constant) })
	pieces("mmr_coef", func(p *Piece) string {
		text := "{"
		for _, order := range p.Regression[:p.RegressionOrder] {
			for _, v := range order {
				text += fmt.Sprintf("%d ", v)
			}
		}
		return text + "}"
	})
}

// color adds the description of a [Color].
func (d *describer) color(c *Color) {
	d.WriteString("    color metadata: ")
	d.field("dm_metadata_id", c.ID)
	d.field("scene_refresh_flag", c.SceneRefresh)
	d.numbers("ycc_to_rgb_matrix", c.ToRGB[:])
	d.numbers("ycc_to_rgb_offset", c.Offset[:])
	d.numbers("rgb_to_lms_matrix", c.ToLMS[:])
	d.field("signal_eotf", c.Transfer)
	for i, v := range c.TransferParameters {
		d.field(fmt.Sprintf("signal_eotf_param%d", i), v)
	}
	d.field("signal_bit_depth", c.Depth)
	d.field("signal_color_space", c.Space)
	d.field("signal_chroma_format", c.ChromaFormat)
	d.field("signal_full_range_flag", c.Range)
	d.field("source_min_pq", c.MinPQ)
	d.field("source_max_pq", c.MaxPQ)
	d.field("source_diagonal", c.Diagonal)
}
