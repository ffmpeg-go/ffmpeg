// Tests for the headers of H.264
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

package h264_test

import (
	"encoding/binary"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/internal/cbstest"

	_ "github.com/avsuite-go/ffmpeg/internal/components"
)

// TestSyntax reads and writes random headers.
func TestSyntax(t *testing.T) {
	for seed := range uint64(20) {
		cbstest.CheckCopy(t, avcodec.H264, slices.Concat(cbstest.H264(t, seed, 10)...))
	}
}

// TestTrace compares the elements of random headers with those of FFmpeg.
func TestTrace(t *testing.T) {
	for seed := range uint64(20) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			cbstest.CompareTrace(t, "h264", cbstest.Join(t, avcodec.H264, cbstest.H264(t, seed, 10)))
		})
	}
}

// TestFilters compares the packets of the filters with those of FFmpeg.
func TestFilters(t *testing.T) {
	file := cbstest.Join(t, avcodec.H264, cbstest.H264(t, 4, 10))
	// This filter moves the rotation from the stream to the side data. The next filter then moves it back.
	const extract = ",h264_metadata=display_orientation=extract,h264_metadata=display_orientation=insert"
	for _, description := range []string{
		"h264_metadata=display_orientation=insert:rotate=30:flip=horizontal" + extract,
		"h264_metadata=display_orientation=insert:rotate=-100:flip=vertical" + extract,
		"h264_metadata=display_orientation=insert:rotate=270:flip=horizontal+vertical" + extract,
		"h264_metadata",
		"h264_metadata=aud=insert:level=auto:delete_filler=1",
		"h264_metadata=aud=remove:level=1b",
		"h264_metadata=sample_aspect_ratio=4/3:video_format=2:colour_primaries=5:transfer_characteristics=6:matrix_coefficients=7",
		"h264_metadata=sample_aspect_ratio=70000/7:video_full_range_flag=1:chroma_sample_loc_type=1:overscan_appropriate_flag=1",
		"h264_metadata=tick_rate=60000/1001:zero_new_constraint_set_flags=1",
		"h264_metadata=crop_left=4:crop_right=8:crop_top=16:crop_bottom=0",
		"h264_metadata=sei_user_data=086f3693-b7b3-4f2c-9653-21492feee5b8+hello",
		"h264_metadata=display_orientation=insert:rotate=33.3:flip=vertical",
		"h264_metadata=display_orientation=remove",
		"filter_units=remove_types=6|12", "filter_units=pass_types=5-8",
		"filter_units=discard=nonkey", "filter_units=discard=nonintra", "filter_units=discard=bidir", "filter_units=discard=nonref",
		"h264_redundant_pps", "h264_redundant_pps,h264_metadata=aud=insert",
	} {
		t.Run(description, func(t *testing.T) { cbstest.CompareFilter(t, "h264", file, description) })
	}
}

// TestOptionErrors gives bad options to the filter.
func TestOptionErrors(t *testing.T) {
	for _, options := range []string{"sei_user_data=hello", "sei_user_data=086f+hello", "level=high", "aud=extract", "crop_top=-3"} {
		format := avcodec.BitstreamFormat{Parameters: avcodec.Parameters{ID: avcodec.H264}}
		if _, err := avcodec.ParseBitstreamFilters("h264_metadata="+options, &format); err == nil {
			t.Errorf("there is no error for %s", options)
		}
	}
}

// TestRecord reads parameter sets from the configuration record of an MP4 file, and a picture with sizes before its units.
func TestRecord(t *testing.T) {
	units := slices.Concat(cbstest.H264(t, 0, 1)...)
	sized := func(sizeBytes int, u cbs.Unit) []byte {
		data := nal.AppendPayload(nil, u.Data)
		size := binary.BigEndian.AppendUint32(nil, uint32(len(data)))
		return append(size[4-sizeBytes:], data...)
	}
	const sps, pps = 1, 2 // The positions in the list. The delimiter is before them.
	record := slices.Concat([]byte{1, 0, 0, 0, 0xFD, 0xE1}, sized(2, units[sps]), []byte{1}, sized(2, units[pps]))
	s, err := cbs.NewStream(avcodec.H264)
	if err != nil {
		t.Fatal(err)
	}
	if sets, err := s.Read(record, true); err != nil || len(sets) != 2 {
		t.Fatalf("got %d parameter sets and the error %v", len(sets), err)
	}
	var packet []byte
	for _, u := range units[pps+1:] {
		packet = append(packet, sized(2, u)...)
	}
	got, err := s.Read(packet, false)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, units[pps+1:]) {
		t.Error("the units of the packet are different")
	}
	for size := range record {
		if _, err := s.Codec.Split(record[:size], true); err == nil && size > 0 {
			t.Errorf("there is no error for a record of %d bytes", size)
		}
	}
}

// FuzzSyntax reads the units that the fuzzer makes. If the program can read a unit, it can also write the unit again.
func FuzzSyntax(f *testing.F) {
	for seed := range uint64(5) {
		f.Add(cbstest.Join(f, avcodec.H264, cbstest.H264(f, seed, 3)))
	}
	f.Fuzz(func(t *testing.T, data []byte) { cbstest.CheckDamaged(t, avcodec.H264, data) })
}

// BenchmarkRead reads the headers of a stream.
func BenchmarkRead(b *testing.B) {
	cbstest.BenchmarkRead(b, avcodec.H264, cbstest.Join(b, avcodec.H264, cbstest.H264(b, 1, 20)))
}

// BenchmarkWrite writes the headers of a stream.
func BenchmarkWrite(b *testing.B) {
	cbstest.BenchmarkWrite(b, avcodec.H264, cbstest.Join(b, avcodec.H264, cbstest.H264(b, 1, 20)))
}
