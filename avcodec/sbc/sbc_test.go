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

package sbc

import (
	"bytes"
	_ "embed"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

//go:embed testdata/decoders.txt
var decoders string

// correct writes correct headers in a packet with random numbers. The number of bits for a sample is the second byte of the header.
// The value 256 is for mSBC.
//
// Parameters:
//   - p: the format of the stream.
//   - packet: the packet. The function changes it.
func correct(p *avcodec.Parameters, packet []byte) {
	for count := 0; len(packet) >= headerBytes; count++ {
		packet[0], packet[1] = syncByte, byte(p.BitsPerCodedSample)
		packet[2] = byte(10 + count*17%60)
		if p.BitsPerCodedSample == 256 {
			packet[0], packet[1], packet[2] = speechByte, 0, 0
		}
		h, _ := readHeader(packet)
		size, bits := h.size(), 32+4*h.bands*h.channels
		if h.mode == jointStereo {
			bits += h.bands
		}
		if size > len(packet) {
			return
		}
		packet[3] = checksum(packet, bits)
		packet = packet[size:]
	}
}

// TestDecoders compares the samples with the samples of the C version.
func TestDecoders(t *testing.T) { codectest.CheckList(t, decoders, correct) }

// FuzzDecoders gives random packets to the decoder.
func FuzzDecoders(f *testing.F) { codectest.FuzzList(f, decoders) }

// BenchmarkDecoders measures the speed of the decoder.
func BenchmarkDecoders(b *testing.B) { codectest.BenchmarkDecoders(b, decoders, correct) }

// TestParser cuts a stream into parts of some sizes. The parser must find the frames again.
func TestParser(t *testing.T) {
	var frames [][]byte
	var file []byte
	noise := testmedia.Noise(100 * 2000)
	for i := range 100 {
		packet := noise[i*2000:][:2000]
		correct(&avcodec.Parameters{BitsPerCodedSample: i * 37 % 257}, packet)
		h, _ := readHeader(packet)
		frames = append(frames, packet[:h.size()])
		file = append(file, frames[i]...)
	}
	for _, size := range []int{len(file), 4096, 1000} {
		parent, stream := avcodec.NewParser("sbc"), new(avcodec.Parameters)
		count := 0
		for rest := file; ; {
			part := rest[:min(size, len(rest))]
			frame, used := parent.Parse(stream, part, 0, 0, 0)
			rest = rest[used:]
			if len(frame) > 0 {
				if count >= len(frames) || !bytes.Equal(frame, frames[count]) {
					t.Fatalf("part size %d: frame %d is not correct", size, count)
				}
				count++
			} else if len(part) == 0 {
				break
			}
		}
		if count != len(frames) {
			t.Errorf("part size %d: got %d frames, want %d", size, count, len(frames))
		}
	}
}
