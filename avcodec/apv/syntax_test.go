// Tests of the headers of APV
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

package apv_test

import (
	"encoding/binary"
	"fmt"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/apv"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/internal/cbstest"

	_ "github.com/avsuite-go/ffmpeg/internal/components"
)

// makeFile returns an APV file with random access units. It has only the types of units that FFmpeg can read.
//
// Parameters:
//   - tb, seed, count: refer to [cbstest.APV].
//   - without: more types that the file must not have.
func makeFile(tb testing.TB, seed uint64, count int, without ...int) (file []byte) {
	tb.Helper()
	without = append(without, apv.UnitInformation, apv.UnitFiller)
	for _, units := range cbstest.APV(tb, seed, count) {
		units = slices.DeleteFunc(units, func(u cbs.Unit) bool { return slices.Contains(without, u.Type) })
		data := cbstest.Join(tb, avcodec.APV, [][]cbs.Unit{units})
		file = binary.BigEndian.AppendUint32(file, uint32(len(data)))
		file = append(file, data...)
	}
	return file
}

// TestSyntax reads and writes random headers.
func TestSyntax(t *testing.T) {
	for seed := range uint64(20) {
		units := slices.Concat(cbstest.APV(t, seed, 10)...)
		cbstest.CheckCopy(t, avcodec.APV, units)
	}
}

// TestTrace compares the elements of random headers with those of FFmpeg.
func TestTrace(t *testing.T) {
	for seed := range uint64(20) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) { cbstest.CompareTrace(t, "apv", makeFile(t, seed, 10)) })
	}
}

// TestFilters compares the packets of the filters with those of FFmpeg.
func TestFilters(t *testing.T) {
	for seed := range uint64(5) {
		file := makeFile(t, seed, 1)
		for _, description := range []string{
			"apv_metadata=color_primaries=9", "apv_metadata=transfer_characteristics=16:matrix_coefficients=9:full_range_flag=pc",
			"filter_units=remove_types=66", "filter_units=pass_types=1-2",
		} {
			t.Run(fmt.Sprint(description, seed), func(t *testing.T) { cbstest.CompareFilter(t, "apv", file, description) })
		}
	}
}

// TestDeleteFiller compares the filter that removes the bytes without a function with that of FFmpeg.
func TestDeleteFiller(t *testing.T) {
	for seed := range uint64(20) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			// FFmpeg removes the bytes from all tiles only if the frames have the same number of tiles.
			file := makeFile(t, seed, 5, apv.UnitNonPrimaryFrame, apv.UnitPreviewFrame, apv.UnitAlphaFrame)
			cbstest.CompareFilter(t, "apv", file, "apv_metadata=delete_filler=1")
		})
	}
}

// FuzzSyntax reads the access units that the fuzzer makes. If the program can read an access unit, it can also write it again.
func FuzzSyntax(f *testing.F) {
	for seed := range uint64(5) {
		f.Add(cbstest.Join(f, avcodec.APV, cbstest.APV(f, seed, 1)))
	}
	f.Fuzz(func(t *testing.T, data []byte) { cbstest.CheckDamaged(t, avcodec.APV, data) })
}

// BenchmarkRead reads the headers of an access unit.
func BenchmarkRead(b *testing.B) {
	cbstest.BenchmarkRead(b, avcodec.APV, cbstest.Join(b, avcodec.APV, cbstest.APV(b, 1, 1)))
}

// BenchmarkWrite writes the headers of an access unit.
func BenchmarkWrite(b *testing.B) {
	cbstest.BenchmarkWrite(b, avcodec.APV, cbstest.Join(b, avcodec.APV, cbstest.APV(b, 1, 1)))
}
