// Tests for EVC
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

package evc_test

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/evc"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/evctest"
)

// merge sends units to the filter evc_frame_merge, and returns the packets that it makes.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - units: the data of each packet. The time of a packet is its index.
func merge(tb testing.TB, units ...[]byte) (packets []avcodec.Packet, err error) {
	tb.Helper()
	filter, err := avcodec.NewBitstreamFilter(
		"evc_frame_merge", &avcodec.BitstreamFormat{Parameters: avcodec.Parameters{Type: avcodec.Video, ID: avcodec.EVC}}, nil)
	if err != nil {
		tb.Fatal(err)
	}
	emit := func(p *avcodec.Packet) error {
		packets = append(packets, *p.Take())
		return nil
	}
	for i, data := range units {
		if err := filter.Filter(&avcodec.Packet{Data: data, PTS: int64(i), DTS: avutil.NoTimestamp}, emit); err != nil {
			return packets, err
		}
	}
	return packets, filter.Filter(nil, emit)
}

// split returns the units of a stream with their sizes.
//
// Parameters:
//   - file: the stream.
func split(file []byte) (units [][]byte) {
	for len(file) > 0 {
		size := evc.SizeBytes + int(binary.BigEndian.Uint32(file))
		units = append(units, file[:size:size])
		file = file[size:]
	}
	return units
}

// TestMerge makes sure that the filter keeps all data, and that the size of the input packets has no effect.
func TestMerge(t *testing.T) {
	for seed := range uint64(50) {
		file := evctest.Stream(seed, 40)
		byUnit, err := merge(t, split(file)...)
		if err != nil {
			t.Fatalf("stream %d: %v", seed, err)
		}
		whole, err := merge(t, file)
		if err != nil || len(whole) != len(byUnit) {
			t.Fatalf("stream %d: %d packets from one packet and %d from the units, error %v", seed, len(whole), len(byUnit), err)
		}
		var data []byte
		for i := range byUnit {
			if !bytes.Equal(byUnit[i].Data, whole[i].Data) {
				t.Errorf("stream %d: packet %d is different", seed, i)
			}
			data = append(data, byUnit[i].Data...)
		}
		if !bytes.Equal(data, file) {
			t.Errorf("stream %d: the packets do not contain all units", seed)
		}
		if whole[0].PTS != 0 || len(whole) > 1 && whole[1].PTS != avutil.NoTimestamp {
			t.Errorf("stream %d: only the first picture of a packet can have its time", seed)
		}
	}
}

// TestDamaged makes sure that the filter reports units that are not correct.
func TestDamaged(t *testing.T) {
	units := split(evctest.Stream(1, 2))
	for name, input := range map[string][][]byte{
		"empty unit":            {{0, 0, 0, 0}},
		"short size":            {{0, 0, 1}},
		"large size":            {{0, 0, 0, 9, 1, 2}},
		"unit without a header": {{0, 0, 0, 1, 2}},
		"no parameter sets":     units[len(units)-1:],
	} {
		if packets, err := merge(t, input...); err == nil {
			t.Errorf("%s: no error, and %d packets", name, len(packets))
		}
	}
}

// BenchmarkMerge measures the filter, which reads all headers.
func BenchmarkMerge(b *testing.B) {
	units := split(evctest.Stream(1, 200))
	for b.Loop() {
		if _, err := merge(b, units...); err != nil {
			b.Fatal(err)
		}
	}
}

// FuzzRead sends data from the fuzzer to the filter and to the parser.
func FuzzRead(f *testing.F) {
	for seed := range uint64(8) {
		f.Add(evctest.Stream(seed, 20))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		merge(t, data) //nolint:errcheck // Only a panic is an error here.
		for _, extradata := range [][]byte{nil, data} {
			stream := &avcodec.Parameters{Type: avcodec.Video, ID: avcodec.EVC, Extradata: extradata}
			avcodec.NewParser(avcodec.EVC).Parse(stream, data, 0, 0, 0)
		}
	})
}
