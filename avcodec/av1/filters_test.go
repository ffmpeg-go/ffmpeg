// Tests for the syntax and the bitstream filters of AV1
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

package av1_test

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/av1"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cbstest"

	_ "github.com/avsuite-go/ffmpeg/internal/components"
)

// join returns the bytes of several packets.
//
// Parameters:
//   - packets: the packets.
func join(packets [][]cbs.Unit) []byte { return cbs.Concatenate(slices.Concat(packets...)) }

// TestSyntax reads and writes random headers.
func TestSyntax(t *testing.T) {
	for seed := range uint64(20) {
		cbstest.CheckCopy(t, avcodec.AV1, slices.Concat(cbstest.AV1(t, seed, 10)...))
	}
}

// TestTrace compares the elements of random headers with those of FFmpeg.
func TestTrace(t *testing.T) {
	for seed := range uint64(20) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) { cbstest.CompareTrace(t, "obu", join(cbstest.AV1(t, seed, 10))) })
	}
}

// filter sends packets through bitstream filters.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - description: the filters.
//   - packets: the packets. Their times are their positions in the list.
func filter(tb testing.TB, description string, packets ...[]byte) (result []*avcodec.Packet) {
	tb.Helper()
	f, err := avcodec.ParseBitstreamFilters(description, &avcodec.BitstreamFormat{Parameters: avcodec.Parameters{ID: avcodec.AV1}})
	if err != nil {
		tb.Fatal(err)
	}
	emit := func(p *avcodec.Packet) error {
		result = append(result, p.Take())
		return nil
	}
	for i, data := range packets {
		if err := f.Filter(&avcodec.Packet{Data: bytes.Clone(data), PTS: int64(i), DTS: int64(i)}, emit); err != nil {
			tb.Fatal(err)
		}
	}
	if err := f.Filter(nil, emit); err != nil {
		tb.Fatal(err)
	}
	return result
}

// TestSplitAndMerge divides temporal units into frames and makes them again.
func TestSplitAndMerge(t *testing.T) {
	var packets [][]byte
	frames := 0
	for _, units := range cbstest.AV1(t, 1, 10) {
		packets = append(packets, cbs.Concatenate(units))
		for _, u := range units {
			if av1.UnitType(u.Type) == av1.Frame {
				frames++
			}
		}
	}
	split := filter(t, "av1_frame_split", packets...)
	if len(split) != frames || frames == len(packets) {
		t.Errorf("got %d packets, want %d", len(split), frames)
	}
	var parts [][]byte
	reader, _ := cbs.NewStream(avcodec.AV1)
	for _, p := range split {
		units, err := reader.Read(p.Data, false)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(units, func(u cbs.Unit) bool { return av1.UnitType(u.Type) == av1.Frame })
		isVisible := units[i].Content.(*av1.OBU).FrameHeader.ShowFrame
		isFull := bytes.Equal(p.Data, packets[p.DTS]) // The filter does not change this packet.
		if !isFull && isVisible != (p.PTS != avutil.NoTimestamp) {
			t.Errorf("the time is %d for a packet with a visible frame: %t", p.PTS, isVisible)
		}
		parts = append(parts, p.Data)
	}
	merged := filter(t, "av1_frame_merge", parts...)
	if len(merged) != len(packets) {
		t.Fatalf("got %d temporal units, want %d", len(merged), len(packets))
	}
	for i, p := range merged {
		if !bytes.Equal(p.Data, packets[i]) {
			t.Errorf("temporal unit %d is different", i)
		}
	}
}

// TestFilters compares the results of the filters with those of FFmpeg.
func TestFilters(t *testing.T) {
	for _, description := range []string{
		"av1_frame_split", "av1_frame_split,av1_frame_merge", "av1_metadata=td=remove:delete_padding=1",
		"av1_metadata=td=remove,av1_metadata=td=insert", "av1_metadata=color_range=pc:chroma_sample_position=vertical",
		"av1_metadata=color_primaries=9:transfer_characteristics=16:matrix_coefficients=9:color_range=tv",
		"av1_metadata=num_ticks_per_picture=2:tick_rate=60000/1001",
		"filter_units=pass_types=1-4|6", "filter_units=remove_types=15", "filter_units=remove_types=1-5",
	} {
		file := join(cbstest.AV1(t, 3, 5))
		if strings.Contains(description, "tick_rate") {
			// The timing information changes the syntax of the frames. Thus use a file with only one frame.
			file = join(cbstest.AV1(t, 5, 1))
		}
		cbstest.CompareFilter(t, "obu", file, description)
	}
}

// TestFilterErrors gives bad packets to the filters.
func TestFilterErrors(t *testing.T) {
	delimiter, sequence := []byte{0x12, 0}, []byte{0x0A, 1, 0}
	for _, c := range []struct {
		description string
		packets     [][]byte
	}{
		{"av1_frame_merge", [][]byte{nil}},
		{"av1_frame_merge", [][]byte{{0x7A, 1, 0x80}}},
		{"av1_frame_merge", [][]byte{append(delimiter, delimiter...)}},
		{"av1_metadata", [][]byte{sequence}},
		{"av1_metadata=td=change", nil},
		{"av1_metadata=color_primaries=300", nil},
	} {
		f, err := avcodec.ParseBitstreamFilters(c.description, &avcodec.BitstreamFormat{Parameters: avcodec.Parameters{ID: avcodec.AV1}})
		for i := 0; i < len(c.packets) && err == nil; i++ {
			err = f.Filter(&avcodec.Packet{Data: c.packets[i]}, func(*avcodec.Packet) error { return nil })
		}
		if err == nil {
			t.Errorf("%s: there is no error for the packets % x", c.description, c.packets)
		}
	}
}

// TestDescribe reads the properties of random streams with the parser.
func TestDescribe(t *testing.T) {
	for seed := range uint64(20) {
		for i, units := range cbstest.AV1(t, seed, 3) {
			p := avcodec.NewParser(avcodec.AV1)
			p.Complete = true
			var format avcodec.Parameters
			data := cbs.Concatenate(units)
			frame, used := p.Parse(&format, data, 0, 0, -1)
			known := p.Describe(&format)
			if len(frame) != len(data) || used != len(data) || known != (i == 0) || known && format.PixelFormat == avutil.PixelNone {
				t.Errorf("stream %d, packet %d: got %d bytes and the format %+v", seed, i, len(frame), format)
			}
		}
	}
}

// FuzzSyntax reads the units that the fuzzer makes. If the program can read a unit, it can also write the unit again.
func FuzzSyntax(f *testing.F) {
	for seed := range uint64(5) {
		f.Add(join(cbstest.AV1(f, seed, 3)))
	}
	f.Fuzz(func(t *testing.T, data []byte) { cbstest.CheckDamaged(t, avcodec.AV1, data) })
}

// BenchmarkRead reads the headers of a stream.
func BenchmarkRead(b *testing.B) { cbstest.BenchmarkRead(b, avcodec.AV1, join(cbstest.AV1(b, 1, 20))) }

// BenchmarkWrite writes the headers of a stream.
func BenchmarkWrite(b *testing.B) {
	cbstest.BenchmarkWrite(b, avcodec.AV1, join(cbstest.AV1(b, 1, 20)))
}
