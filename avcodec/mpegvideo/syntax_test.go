// Tests of the headers of MPEG-2 video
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

package mpegvideo_test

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
		cbstest.CheckCopy(t, avcodec.MPEG2Video, slices.Concat(cbstest.MPEG2(t, seed, 20)...))
	}
}

// TestTrace compares the elements of random headers with those of FFmpeg.
func TestTrace(t *testing.T) {
	for seed := range uint64(20) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			cbstest.CompareTrace(t, "mpegvideo", cbstest.Join(t, avcodec.MPEG2Video, cbstest.MPEG2(t, seed, 20)))
		})
	}
}

// TestFilters compares the packets of the filters with those of FFmpeg.
func TestFilters(t *testing.T) {
	file := cbstest.Join(t, avcodec.MPEG2Video, cbstest.MPEG2(t, 3, 20))
	for _, description := range []string{
		"mpeg2_metadata", "mpeg2_metadata=display_aspect_ratio=4/3", "mpeg2_metadata=display_aspect_ratio=32/18",
		"mpeg2_metadata=display_aspect_ratio=2.21", "mpeg2_metadata=display_aspect_ratio=5/4",
		"mpeg2_metadata=frame_rate=25", "mpeg2_metadata=frame_rate=120", "mpeg2_metadata=frame_rate=12.3",
		"mpeg2_metadata=frame_rate=1/7", "mpeg2_metadata=frame_rate=1000000000", "mpeg2_metadata=frame_rate=24000/1001",
		"mpeg2_metadata=video_format=2", "mpeg2_metadata=colour_primaries=9:matrix_coefficients=1",
		"mpeg2_metadata=transfer_characteristics=16", "filter_units=remove_types=178",
	} {
		t.Run(description, func(t *testing.T) { cbstest.CompareFilter(t, "mpegvideo", file, description) })
	}
}

// FuzzSyntax reads the units that the fuzzer makes. If the program can read a unit, it can also write the unit again.
func FuzzSyntax(f *testing.F) {
	for seed := range uint64(5) {
		f.Add(cbstest.Join(f, avcodec.MPEG2Video, cbstest.MPEG2(f, seed, 3)))
	}
	f.Fuzz(func(t *testing.T, data []byte) { cbstest.CheckDamaged(t, avcodec.MPEG2Video, data) })
}

// BenchmarkRead reads the headers of a stream.
func BenchmarkRead(b *testing.B) {
	cbstest.BenchmarkRead(b, avcodec.MPEG2Video, cbstest.Join(b, avcodec.MPEG2Video, cbstest.MPEG2(b, 1, 20)))
}

// BenchmarkWrite writes the headers of a stream.
func BenchmarkWrite(b *testing.B) {
	cbstest.BenchmarkWrite(b, avcodec.MPEG2Video, cbstest.Join(b, avcodec.MPEG2Video, cbstest.MPEG2(b, 1, 20)))
}
