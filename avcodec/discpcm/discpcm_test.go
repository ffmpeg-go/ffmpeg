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

package discpcm

import (
	_ "embed"
	"encoding/binary"
	"math/bits"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

//go:embed testdata/decoders.txt
var decoders string

// correct writes a correct header in a packet with random numbers. The bits per sample of the stream select the format.
//
// Parameters:
//   - p: the format of the stream.
//   - packet: the packet. The function changes it.
func correct(p *avcodec.Parameters, packet []byte) {
	if len(packet) < dvdaHeader {
		return
	}
	depth := byte(p.BitsPerCodedSample/4 - 4) // The code for 16, 20 or 24 bits.
	switch p.ID {
	case "pcm_bluray":
		codes := []byte{1, 3, 4, 5, 6, 7, 8, 9, 10, 11}
		packet[2], packet[3] = codes[int(packet[2])%len(codes)]<<4|[]byte{1, 4, 5}[packet[2]%3], (depth+1)<<6
	case "pcm_dvd":
		packet[1], packet[2] = packet[1]&0x30|depth<<6|byte(p.Layout.Channels-1), 0x80
	case "pcm_dvda":
		packet[dvdaLength] = byte(8 + len(packet)%3)
		packet[dvdaBits], packet[dvdaRate] = depth<<4, packet[dvdaRate]&1*0x99
		if packet[0]&1 != 0 {
			packet[dvdaBits] |= depth
		}
		packet[dvdaAssignment] %= byte(len(dvdaAssignments))
	case "s302m":
		binary.BigEndian.PutUint16(packet, uint16(len(packet)-s302Header))
		packet[2], packet[3] = byte(p.Layout.Channels/2-1)<<6, depth<<4
		if packet[4]&3 == 0 && len(packet) >= 32 {
			writeCompressed(packet[s302Header:], int(depth))
		}
	}
}

// writeCompressed writes the start of a compressed stream in an SMPTE 302M packet.
//
// Parameters:
//   - data: the samples of the packet.
//   - depth: the code for the number of bits in a sample.
func writeCompressed(data []byte, depth int) {
	pair := 5 + depth
	first := []uint64{0xf872, 0x6f872, 0x96f872}[depth]
	second := []uint64{0x4e1f, 0x54e1f, 0xa54e1f}[depth]
	clear(data[:2*pair])
	v := first | second<<(20+4*depth)
	for i := range pair {
		data[2*pair+i] = bits.Reverse8(byte(v >> (8 * i)))
	}
}

// TestDecoders compares the samples with the samples of the C version.
func TestDecoders(t *testing.T) { codectest.CheckList(t, decoders, correct) }

// FuzzDecoders gives random packets to the decoders.
func FuzzDecoders(f *testing.F) { codectest.FuzzList(f, decoders) }

// BenchmarkDecoders measures the speed of each decoder.
func BenchmarkDecoders(b *testing.B) { codectest.BenchmarkDecoders(b, decoders, correct) }
