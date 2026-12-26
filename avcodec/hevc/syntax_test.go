// Tests of the coded headers of HEVC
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

package hevc_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/internal/cbstest"

	_ "github.com/avsuite-go/ffmpeg/internal/components"
)

// TestSyntax reads and writes random headers.
func TestSyntax(t *testing.T) {
	for seed := range uint64(20) {
		cbstest.CheckCopy(t, avcodec.HEVC, slices.Concat(cbstest.HEVC(t, seed, 10)...))
	}
}

// TestTrace compares the elements of random headers with those of FFmpeg.
func TestTrace(t *testing.T) {
	for seed := range uint64(20) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			cbstest.CompareTrace(t, "hevc", cbstest.Join(t, avcodec.HEVC, cbstest.HEVC(t, seed, 10)))
		})
	}
}

// TestFilters compares the packets of the filters with those of FFmpeg.
func TestFilters(t *testing.T) {
	file := cbstest.Join(t, avcodec.HEVC, cbstest.HEVC(t, 4, 10))
	for _, description := range []string{
		"hevc_metadata",
		"hevc_metadata=aud=remove:level=5.1", "hevc_metadata=aud=remove,hevc_metadata=aud=insert",
		"hevc_metadata=sample_aspect_ratio=4/3:video_format=2:colour_primaries=5:transfer_characteristics=6:matrix_coefficients=7",
		"hevc_metadata=sample_aspect_ratio=70000/7:video_full_range_flag=1:chroma_sample_loc_type=1",
		"hevc_metadata=tick_rate=60000/1001:num_ticks_poc_diff_one=2", "hevc_metadata=tick_rate=25:num_ticks_poc_diff_one=0",
		"hevc_metadata=tick_rate=30", "hevc_metadata=num_ticks_poc_diff_one=3",
		"hevc_metadata=crop_left=4:crop_right=8:crop_top=16:crop_bottom=0",
		"filter_units=remove_types=39|40", "filter_units=pass_types=16-34",
		"filter_units=discard=nonkey", "filter_units=discard=nonintra", "filter_units=discard=bidir", "filter_units=discard=nonref",
	} {
		t.Run(description, func(t *testing.T) { cbstest.CompareFilter(t, "hevc", file, description) })
	}
}

// TestLevel compares the level that the filter calculates with that of FFmpeg.
func TestLevel(t *testing.T) {
	for seed := range uint64(20) {
		file := cbstest.Join(t, avcodec.HEVC, cbstest.HEVC(t, seed, 1))
		cbstest.CompareFilter(t, "hevc", file, "hevc_metadata=level=auto")
	}
}

// FuzzSyntax reads the units that the fuzzer makes. If the program can read a unit, it can also write the unit again.
func FuzzSyntax(f *testing.F) {
	for seed := range uint64(5) {
		f.Add(cbstest.Join(f, avcodec.HEVC, cbstest.HEVC(f, seed, 3)))
	}
	f.Fuzz(func(t *testing.T, data []byte) { cbstest.CheckDamaged(t, avcodec.HEVC, data) })
}

// BenchmarkRead reads the headers of a stream.
func BenchmarkRead(b *testing.B) {
	cbstest.BenchmarkRead(b, avcodec.HEVC, cbstest.Join(b, avcodec.HEVC, cbstest.HEVC(b, 1, 20)))
}

// BenchmarkWrite writes the headers of a stream.
func BenchmarkWrite(b *testing.B) {
	cbstest.BenchmarkWrite(b, avcodec.HEVC, cbstest.Join(b, avcodec.HEVC, cbstest.HEVC(b, 1, 20)))
}
