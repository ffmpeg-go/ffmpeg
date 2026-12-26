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

package aptx

import (
	_ "embed"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

//go:embed testdata/decoders.txt
var decoders string

// correct changes the parity bits of a packet with random numbers. The number of blocks must be a multiple of 8.
//
// Parameters:
//   - p: the format of the stream.
//   - packet: the packet. The function changes it.
func correct(p *avcodec.Parameters, packet []byte) {
	size, mask := standard.wordSize, byte(1<<5) // The high byte of a word has the bit.
	if p.BitsPerCodedSample == 24 {
		size, mask = highDefinition.wordSize, 1<<3
	}
	for i := 0; i+2*size <= len(packet); i += 2 * size {
		bit := packet[i] & mask
		if i/(2*size)%8 == 7 {
			bit ^= mask
		}
		packet[i+size] = packet[i+size]&^mask | bit
	}
}

// TestDecoders compares the samples with the samples of the C version.
func TestDecoders(t *testing.T) { codectest.CheckList(t, decoders, correct) }

// FuzzDecoders gives random packets to the decoders.
func FuzzDecoders(f *testing.F) { codectest.FuzzList(f, decoders) }

// BenchmarkDecoders measures the speed of each decoder.
func BenchmarkDecoders(b *testing.B) { codectest.BenchmarkDecoders(b, decoders, correct) }

// TestChannels examines that the decoder refuses a stream that is not stereo.
func TestChannels(t *testing.T) {
	if _, err := newDecoder(&avcodec.Parameters{Layout: avutil.Mono}, &standard); err == nil {
		t.Error("the decoder accepts one channel")
	}
}
