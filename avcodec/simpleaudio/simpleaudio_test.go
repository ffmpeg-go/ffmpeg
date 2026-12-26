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

package simpleaudio

import (
	_ "embed"
	"encoding/binary"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

//go:embed testdata/decoders.txt
var decoders string

// correct writes a correct header in a packet with random numbers.
//
// Parameters:
//   - p: the format of the stream.
//   - packet: the packet. The function changes it.
func correct(p *avcodec.Parameters, packet []byte) {
	size, channels := len(packet), p.Layout.Channels
	if size < 8 {
		return
	}
	switch p.ID {
	case "bmv_audio":
		packet[0] = byte(size / bmvBlock)
	case "misc4":
		if start := size%36 - misc4Bytes - 1; start == 5 {
			copy(packet, "\x00\x00\x01\x1b")
		} else if start == 3 {
			copy(packet, "\x01\x1b")
		}
		for i := misc4Bytes; i < size; i += misc4Bytes + 1 {
			packet[i] = 0x55
		}
		packet[size-1] = 0x55
	case "qoa":
		samples := (size-qoaHeader-channels*qoaState)/(8*channels)*qoaSlice - 3
		copy(packet, []byte{byte(channels), 0, 0xac, 0x44, byte(samples >> 8), byte(samples), byte(size >> 8), byte(size)})
	case "smackaudio":
		binary.LittleEndian.PutUint32(packet, uint32(size/4*4))
		packet[4] = packet[4]&^7 | 1 | byte(channels-1)<<1
		if p.BitsPerCodedSample == 16 {
			packet[4] |= 4
		}
	case "westwood_snd1":
		samples := uint16(size)
		if packet[4]&3 != 0 {
			samples *= 2 // The packet is compressed.
		}
		binary.LittleEndian.PutUint16(packet, samples)
		binary.LittleEndian.PutUint16(packet[2:], uint16(size))
	}
}

// TestDecoders compares the samples with the samples of the C version.
func TestDecoders(t *testing.T) { codectest.CheckList(t, decoders, correct) }

// FuzzDecoders gives random packets to the decoders.
func FuzzDecoders(f *testing.F) { codectest.FuzzList(f, decoders) }

// BenchmarkDecoders measures the speed of each decoder.
func BenchmarkDecoders(b *testing.B) { codectest.BenchmarkDecoders(b, decoders, correct) }
