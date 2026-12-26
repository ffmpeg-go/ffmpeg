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

package hca

import (
	_ "embed"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

//go:embed testdata/decoders.txt
var decoders string

// correct writes the start code in a packet with random numbers. A packet of a stream without a header gets a header.
//
// Parameters:
//   - p: the format of the stream.
//   - packet: the packet. The function changes it.
func correct(p *avcodec.Parameters, packet []byte) {
	if len(p.Extradata) == 0 && len(packet) > 60 {
		packet = packet[copy(packet, "HCA\x00\x02\x00\x00\x28fmt\x00\x02\x00\xac\x44\x00\x00\x00\x10\x00\x00\x00\x00"+
			"comp\x01\x00\x01\x0f\x01\x00\x70\x30\x10\x08\x00\x00"):]
	}
	copy(packet, "\xff\xff")
}

// TestDecoders compares the samples with the samples of the C version.
func TestDecoders(t *testing.T) { codectest.CheckList(t, decoders, correct) }

// FuzzDecoders gives random packets to the decoder.
func FuzzDecoders(f *testing.F) { codectest.FuzzList(f, decoders) }

// BenchmarkDecoders measures the speed of the decoder.
func BenchmarkDecoders(b *testing.B) { codectest.BenchmarkDecoders(b, decoders, correct) }
