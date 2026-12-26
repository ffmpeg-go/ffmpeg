// Dynamic HDR metadata in the output of ffprobe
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

// Ported to Go from fftools/ffprobe.c in FFmpeg 9.1.

package main

import "github.com/avsuite-go/ffmpeg/avcodec"

// showHDR10Plus writes how a display must change the brightness of a scene.
//
// Parameters:
//   - m: the metadata.
func (v sideDataView) showHDR10Plus(m avcodec.HDR10Plus) {
	w := v.w
	w.Integer("application version", int64(m.Version))
	w.Integer("num_windows", int64(m.WindowCount))
	windows := m.Windows[:min(int(m.WindowCount), len(m.Windows))]
	for i, window := range windows {
		if i > 0 { // The first window is the full picture.
			v.showEllipse(window)
		}
	}
	v.rational("targeted_system_display_maximum_luminance", m.Target)
	v.showPeaks("targeted_system_display", m.TargetPeak)
	for _, window := range windows {
		for _, component := range window.LargestComponents {
			v.rational("maxscl", component)
		}
		v.rational("average_maxrgb", window.AverageLargest)
		w.Integer("num_distribution_maxrgb_percentiles", int64(window.PercentileCount))
		for _, part := range window.Percentiles[:min(int(window.PercentileCount), len(window.Percentiles))] {
			w.Integer("distribution_maxrgb_percentage", int64(part.Percentage))
			v.rational("distribution_maxrgb_percentile", part.Value)
		}
		v.rational("fraction_bright_pixels", window.BrightPixels)
	}
	v.showPeaks("mastering_display", m.SourcePeak)
	for _, window := range windows {
		if window.HasToneMapping != 0 {
			v.rational("knee_point_x", window.KneeX)
			v.rational("knee_point_y", window.KneeY)
			w.Integer("num_bezier_curve_anchors", int64(window.AnchorCount))
			for _, anchor := range window.Anchors[:min(int(window.AnchorCount), len(window.Anchors))] {
				v.rational("bezier_curve_anchors", anchor)
			}
		}
		if window.HasSaturationMapping != 0 {
			v.rational("color_saturation_weight", window.SaturationWeight)
		}
	}
}

// showEllipse writes the position of a window and its ellipse.
//
// Parameters:
//   - window: the window.
func (v sideDataView) showEllipse(window avcodec.HDR10PlusWindow) {
	v.rational("window_upper_left_corner_x", window.Left)
	v.rational("window_upper_left_corner_y", window.Top)
	v.rational("window_lower_right_corner_x", window.Right)
	v.rational("window_lower_right_corner_y", window.Bottom)
	v.w.Integer("center_of_ellipse_x", int64(window.CenterX))
	v.w.Integer("center_of_ellipse_y", int64(window.CenterY))
	v.w.Integer("rotation_angle", int64(window.Angle))
	v.w.Integer("semimajor_axis_internal_ellipse", int64(window.InternalMajorAxis))
	v.w.Integer("semimajor_axis_external_ellipse", int64(window.ExternalMajorAxis))
	v.w.Integer("semiminor_axis_external_ellipse", int64(window.ExternalMinorAxis))
	v.w.Integer("overlap_process_option", int64(window.OverlapMode))
}

// showPeaks writes the largest luminance in each part of a display.
//
// Parameters:
//   - display: the start of the names of the fields.
//   - grid: the values.
func (v sideDataView) showPeaks(display string, grid avcodec.PeakGrid) {
	if grid.Present == 0 {
		return
	}
	v.w.Integer("num_rows_"+display+"_actual_peak_luminance", int64(grid.Rows))
	v.w.Integer("num_cols_"+display+"_actual_peak_luminance", int64(grid.Columns))
	for _, row := range grid.Values[:min(int(grid.Rows), len(grid.Values))] {
		for _, value := range row[:min(int(grid.Columns), len(row))] {
			v.rational(display+"_actual_peak_luminance", value)
		}
	}
}
