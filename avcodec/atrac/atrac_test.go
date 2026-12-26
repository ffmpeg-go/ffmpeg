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

package atrac

import (
	_ "embed"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

//go:embed testdata/decoders.txt
var decoders string

// correct writes a valid header for each channel. All other bits stay random.
//
// Parameters:
//   - p: the format of the stream.
//   - packet: the packet. The function changes it.
func correct(p *avcodec.Parameters, packet []byte) {
	channels := p.Layout.Channels
	size := len(packet) / channels
	switch p.ID {
	case atrac1ID:
		for ; len(packet) >= unitSize; packet = packet[unitSize:] {
			packet[0] = [4]byte{0xac, 0, 0x8c, 0x20}[packet[0]&3]
			packet[1] &= 0x43 // There is a small number of groups.
			for i := range 20 / 2 {
				packet[2+i] &= 0x55
			}
		}
	case plusID, plusLosslessID: // The start contains the number of channels and the number of groups. The groups are not silent.
		packet[0] = byte(min(channels, 2)-1)<<5 | packet[0]&0x1f
		if packet[0]&0x1c == 0x1c {
			packet[0] ^= 4
		}
		packet[1] &= 0x7f
	case atrac3ID, atrac3LosslessID:
		isJoint := len(p.Extradata) == 14 && p.Extradata[6] != 0
		for i := range channels {
			start := packet[i*size:][:size]
			hasTones := start[2]&3 == 0
			start[2] &= 0x7f         // There are not more coefficients than the data can contain.
			if isJoint && i&1 != 0 { // The bytes have the opposite order. The first twelve bits are for the weight and the matrices.
				slices.Reverse(start)
				start[1], start[2] = start[1]|3<<2, start[2]&0x1f
				if !hasTones {
					start[1], start[2] = start[1]&^3, 0
				}
				slices.Reverse(start)
				continue
			}
			start[0], start[1] = channelStart<<2|start[0]&3, start[1]&0x1f // The first band does not have changes of the volume.
			if !hasTones {
				start[0], start[1] = channelStart<<2, 0
			}
			if len(p.Extradata) == 12 { // The data is scrambled.
				start[0], start[1] = start[0]^0x53, start[1]^0x7f
			}
		}
	}
}

// TestDecoders compares the samples with the samples of the C version.
func TestDecoders(t *testing.T) { codectest.CheckList(t, decoders, correct) }

// FuzzDecoders gives random packets to the decoders.
func FuzzDecoders(f *testing.F) { codectest.FuzzList(f, decoders) }

// BenchmarkDecoders measures the speed of each decoder.
func BenchmarkDecoders(b *testing.B) { codectest.BenchmarkDecoders(b, decoders, correct) }
