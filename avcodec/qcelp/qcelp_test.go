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

package qcelp

import (
	_ "embed"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

//go:embed testdata/decoders.txt
var decoders string

// correct makes most of the random packets valid.
//
// Parameters:
//   - packet: the packet. The function changes it.
func correct(_ *avcodec.Parameters, packet []byte) {
	rate := slices.Index(packetSizes, len(packet))
	if rate < 0 || packet[0] >= 224 {
		return
	}
	packet[0] = byte(rate)
	switch rate {
	case rateOctave:
		packet[3] &= 0x0f
	case rateQuarter: // The volumes must be almost the same.
		packet[5] = packet[5]&0x33 | 0x44
		packet[6] = packet[6]&0x33 | 0x44
		packet[7] = packet[7]&0x0f | 0x10
	case rateFull:
		packet[33] &= 0x3f
	}
}

// TestDecoders compares the samples with the samples of the C version.
func TestDecoders(t *testing.T) { codectest.CheckList(t, decoders, correct) }

// FuzzDecoders gives random packets to the decoders.
func FuzzDecoders(f *testing.F) { codectest.FuzzList(f, decoders) }

// BenchmarkDecoders measures the speed of each decoder.
func BenchmarkDecoders(b *testing.B) { codectest.BenchmarkDecoders(b, decoders, correct) }
