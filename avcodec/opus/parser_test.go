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

package opus

import (
	"bytes"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

// addControl puts the header for MPEG transport streams before a packet.
//
// Parameters:
//   - packet: the packet.
//   - flags: the bits 0x10 and 0x08 for the samples to remove, and 0x04 for an extension.
func addControl(packet []byte, flags byte) []byte {
	header := []byte{0x7F, 0xE0 | flags}
	size := len(packet)
	for ; size >= 255; size -= 255 {
		header = append(header, 255)
	}
	header = append(header, byte(size))
	if flags&0x10 != 0 {
		header = append(header, 1, 56)
	}
	if flags&0x08 != 0 {
		header = append(header, 0, 10)
	}
	if flags&0x04 != 0 {
		header = append(header, 2, 7, 7)
	}
	return append(header, packet...)
}

// TestParser finds the packets in an MPEG transport stream, with blocks of different sizes.
func TestParser(t *testing.T) {
	var stream []byte
	var want [][]byte
	for i, flags := range []byte{0, 0x10, 0x18, 0x04, 0, 0x1C} {
		packet := append([]byte{31 << 3}, bytes.Repeat([]byte{byte(i)}, 200*i+3)...)
		want = append(want, packet)
		stream = append(stream, addControl(packet, flags)...)
	}
	for _, block := range []int{len(stream), 1500} {
		if got := codectest.Parse(t, avcodec.Opus, stream, block); !slices.EqualFunc(got, want, bytes.Equal) {
			t.Errorf("blocks of %d bytes: got %d packets, want %d", block, len(got), len(want))
		}
	}
}

// TestPacketDuration examines the number of samples in packets.
func TestPacketDuration(t *testing.T) {
	for _, test := range []struct {
		packet  []byte
		samples int64 // It is negative for an error.
	}{
		{nil, -1}, {[]byte{3}, -1}, {[]byte{0}, 480}, {[]byte{3 << 3}, 2880}, {[]byte{12<<3 | 1}, 960}, {[]byte{13 << 3}, 960},
		{[]byte{16 << 3}, 120}, {[]byte{19<<3 | 2}, 1920}, {[]byte{17<<3 | 3, 0xC5}, 1200},
	} {
		samples, correct := PacketDuration(test.packet)
		if correct != (test.samples >= 0) || correct && samples != test.samples {
			t.Errorf("% x: got %d, %t", test.packet, samples, correct)
		}
	}
}

// TestMetadataFilter changes the gain of a stream.
func TestMetadataFilter(t *testing.T) {
	_, stream := openSynthetic(1, 2, 100, 0, 31)
	format := avcodec.BitstreamFormat{Parameters: *stream}
	if _, err := avcodec.ParseBitstreamFilters("opus_metadata=gain=-512", &format); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		extradata []byte
		gain      int
	}{{stream.Extradata, 100}, {format.Extradata, -512}} {
		if h, err := parseHeader(test.extradata, 0); err != nil || h.gain != test.gain {
			t.Errorf("got %+v, %v, want a gain of %d", h, err, test.gain)
		}
	}
	format = avcodec.BitstreamFormat{Parameters: avcodec.Parameters{ID: avcodec.Opus}}
	if _, err := avcodec.ParseBitstreamFilters("opus_metadata", &format); err == nil {
		t.Error("got no error for a stream without a header")
	}
}

// FuzzParser gives incorrect streams to the parser.
func FuzzParser(f *testing.F) {
	f.Add(addControl([]byte{31 << 3, 1, 2, 3}, 0x1C), 5)
	f.Add([]byte{0x7F, 0xE0, 255, 255, 255, 255}, 3)
	f.Fuzz(func(t *testing.T, data []byte, block int) {
		if block < 1 || block > 1<<16 {
			return
		}
		parser := avcodec.NewParser(avcodec.Opus)
		format := avcodec.Parameters{Type: avcodec.Audio, ID: avcodec.Opus}
		for range 100 {
			part := data[:min(block, len(data))]
			_, used := parser.Parse(&format, part, avutil.NoTimestamp, avutil.NoTimestamp, -1)
			data = data[used:]
		}
	})
}
