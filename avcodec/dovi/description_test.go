// Test of the description of the metadata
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

package dovi

import (
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// TestDescribe examines the lines of a description.
func TestDescribe(t *testing.T) {
	m := &Metadata{Header: Header{Type: 2, Format: 18, FullRange: true, CoefficientBits: 23}, Color: UsualColor()}
	m.Mapping.Curves[0] = Curve{PivotCount: 3, Pivots: [mostPieces + 1]int{0, 512, 1023}}
	m.Mapping.Curves[0].Pieces[0] = Piece{Polynomial: [3]int64{1, 2, -3}, PolynomialOrder: 2}
	m.Mapping.Curves[0].Pieces[1] = Piece{Method: MethodRegression, RegressionOrder: 1, Constant: 5, Regression: [mostOrders][coefficientsInMMR]int64{{1, 2, 3, 4, 5, 6, 7}}}
	lines := strings.Split(m.Describe(&avutil.Frame{}, avutil.DescribeOptions{}), "\n")
	for i, want := range []string{
		"    rpu_type=2; rpu_format=18; vdr_rpu_profile=0; vdr_rpu_level=0; chroma_resampling_explicit_filter_flag=0; coef_data_type=0; " +
			"coef_log2_denom=23; vdr_rpu_normalized_idc=0; bl_video_full_range_flag=1; bl_bit_depth=0; el_bit_depth=0; vdr_bit_depth=0; " +
			"spatial_resampling_filter_flag=0; el_spatial_resampling_filter_flag=0; disable_residual_flag=0",
		"    data mapping: vdr_rpu_id=0; mapping_color_space=0; mapping_chroma_format_idc=0; nlq_method_idc=0; num_x_partitions=0; num_y_partitions=0",
		"      channel 0: pivots={ 0 512 1023 }; mapping_idc={ 0 1 }; poly_order={ 2 0 }; poly_coef={ {1, 2, -3} {0, 0, 0} }; mmr_order={ 0 1 }; " +
			"mmr_constant={ 0 5 }; mmr_coef={ {} {1 2 3 4 5 6 7 } }; nlq_offset=0; vdr_in_max=0; linear_deadzone_slope=0; linear_deadzone_threshold=0",
	} {
		if lines[i] != want {
			t.Errorf("line %d: got %q, want %q", i, lines[i], want)
		}
	}
	const start = "    color metadata: dm_metadata_id=0; scene_refresh_flag=0; ycc_to_rgb_matrix={ 1.168823 0.000000 1.799561 "
	if last := lines[len(lines)-1]; len(lines) != 6 || !strings.HasPrefix(last, start) || !strings.HasSuffix(last, "source_diagonal=42; ") {
		t.Errorf("got the last of %d lines %q", len(lines), last)
	}
}
