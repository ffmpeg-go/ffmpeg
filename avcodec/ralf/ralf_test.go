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

package ralf

import (
	"bytes"
	_ "embed"
	"encoding/binary"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

//go:embed testdata/decoders.txt
var decoders string

// correct writes the table of the sizes in a packet with random numbers. The packet has short blocks.
//
// Parameters:
//   - p: the format of the stream. Its bits per sample give the number of blocks.
//   - packet: the packet. The function changes it.
func correct(p *avcodec.Parameters, packet []byte) {
	blocks, entry := p.BitsPerCodedSample, 14+p.Layout.Channels
	start := 2 + 2*blocks
	size := (len(packet) - start) / blocks
	if size < 1 {
		return
	}
	// Each entry has 16 bits: the size, the flag for a time, and nothing or a zero.
	binary.BigEndian.PutUint16(packet, uint16(16*blocks))
	for i := range blocks {
		binary.BigEndian.PutUint16(packet[2+2*i:], uint16(size<<(16-entry+1)))
		packet[start+i*size] |= 0xF8
	}
}

// TestDecoders compares the samples with the samples of the C version.
func TestDecoders(t *testing.T) { codectest.CheckList(t, decoders, correct) }

// FuzzDecoders examines that incorrect packets do not cause a panic.
func FuzzDecoders(f *testing.F) { codectest.FuzzList(f, decoders) }

// BenchmarkDecoders measures the speed of the decoder.
func BenchmarkDecoders(b *testing.B) { codectest.BenchmarkDecoders(b, decoders, correct) }

// TestParts decodes a packet that is in two parts.
func TestParts(t *testing.T) {
	const blocks, block = 40, 400
	table := binary.BigEndian.AppendUint16(nil, 16*blocks)
	for range blocks {
		table = binary.BigEndian.AppendUint16(table, block<<1)
	}
	full := append(bytes.Clone(table), testmedia.Noise(blocks*block)...)
	for i := range blocks {
		full[len(table)+i*block] |= 0xF8
	}
	header := []byte("LSD:\x01\x03\x00\x00\x00\x02\x00\x10\x00\x00\xac\x44\x00\x00\x20\x00\x00\x00\x00\x00")
	stream := &avcodec.Parameters{Type: avcodec.Audio, SampleRate: 44100, Layout: avutil.Stereo, Extradata: header}
	// The second part repeats the table. The last packet does not have the table of the first part.
	packets := [][]byte{
		full[:fullPacket], append(bytes.Clone(table), full[fullPacket:2*fullPacket-100]...),
		full[:fullPacket], full[fullPacket:],
	}
	codectest.CheckSummary(t, "s16p 1 1088 1 f8643f3d05f5925e", "ralf", stream, packets, map[string]string{})
}
