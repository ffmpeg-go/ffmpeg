// Tests of the units of LCEVC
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

package lcevc_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cbstest"
	"github.com/avsuite-go/ffmpeg/internal/formattest"

	_ "github.com/avsuite-go/ffmpeg/internal/components"
)

// makeFile returns an MPEG-TS file with random units. LCEVC has no file format of its own.
//
// Parameters:
//   - tb, seed, count, extended: refer to [cbstest.LCEVC].
func makeFile(tb testing.TB, seed uint64, count int, extended bool) []byte {
	tb.Helper()
	const frame = 3600 // The duration of a picture with a rate of 25 Hz.
	units := cbstest.LCEVC(tb, seed, count, extended)
	packets := formattest.Packets(0, count, frame, func(i int) ([]byte, bool) {
		return cbstest.Join(tb, avcodec.LCEVC, units[i:i+1]), i == 0
	})
	return formattest.Write(tb, "mpegts", formattest.File{Packets: packets, Setup: func(out *avformat.Output) {
		out.AddStream(avcodec.Parameters{Type: avcodec.Video, ID: avcodec.LCEVC}, avutil.Rational{Num: 1, Den: 90000})
	}})
}

// TestSyntax reads and writes random units.
func TestSyntax(t *testing.T) {
	for seed := range uint64(20) {
		cbstest.CheckCopy(t, avcodec.LCEVC, slices.Concat(cbstest.LCEVC(t, seed, 10, true)...))
	}
}

// TestTrace compares the elements of random units with those of FFmpeg.
func TestTrace(t *testing.T) {
	for seed := range uint64(20) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) { cbstest.CompareTrace(t, "mpegts", makeFile(t, seed, 10, true)) })
	}
}

// TestFilters compares the packets of the filters with those of FFmpeg.
func TestFilters(t *testing.T) {
	for seed := range uint64(5) {
		file := makeFile(t, seed, 10, false)
		for _, description := range []string{
			"lcevc_metadata=delete_filler=1", "lcevc_metadata=overscan_appropriate_flag=1:chroma_sample_loc_type=3",
			"lcevc_metadata=video_format=1:video_full_range_flag=0", "lcevc_metadata=colour_primaries=9:matrix_coefficients=9",
			"lcevc_metadata=transfer_characteristics=16:delete_filler=1", "filter_units=pass_types=29",
		} {
			t.Run(fmt.Sprint(description, seed), func(t *testing.T) { cbstest.CompareFilter(t, "mpegts", file, description) })
		}
	}
}

// TestRecord reads the units in a configuration record of MP4.
func TestRecord(t *testing.T) {
	unit := cbstest.LCEVC(t, 1, 1, true)[0][0].Data
	record := append([]byte{1, 0, 0, 0, 0xC0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 29, 0, 1, byte(len(unit) >> 8), byte(len(unit))}, unit...)
	s, err := cbs.NewStream(avcodec.LCEVC)
	if err != nil {
		t.Fatal(err)
	}
	units, err := s.Codec.Split(record, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(units) != 1 || !slices.Equal(units[0].Data, unit) {
		t.Fatalf("got %d units, want the unit of the record", len(units))
	}
	if _, err := s.Codec.Split(record[:10], true); err == nil {
		t.Fatal("a record that is too short gives no error")
	}
}

// FuzzSyntax reads the packets that the fuzzer makes. If the program can read a packet, it can also write it again.
func FuzzSyntax(f *testing.F) {
	for seed := range uint64(5) {
		f.Add(cbstest.Join(f, avcodec.LCEVC, cbstest.LCEVC(f, seed, 2, true)))
	}
	f.Fuzz(func(t *testing.T, data []byte) { cbstest.CheckDamaged(t, avcodec.LCEVC, data) })
}

// BenchmarkRead reads the units of 10 pictures.
func BenchmarkRead(b *testing.B) {
	cbstest.BenchmarkRead(b, avcodec.LCEVC, cbstest.Join(b, avcodec.LCEVC, cbstest.LCEVC(b, 1, 10, true)))
}

// BenchmarkWrite writes the units of 10 pictures.
func BenchmarkWrite(b *testing.B) {
	cbstest.BenchmarkWrite(b, avcodec.LCEVC, cbstest.Join(b, avcodec.LCEVC, cbstest.LCEVC(b, 1, 10, true)))
}
