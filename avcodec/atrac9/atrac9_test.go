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

package atrac9

import (
	_ "embed"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
	"github.com/avsuite-go/ffmpeg/internal/lfg"
)

//go:embed testdata/decoders.txt
var decoders string

// correct makes most of the blocks valid. It decodes each block, and it writes other random bits if the result is an error.
//
// Parameters:
//   - p: the format of the stream.
//   - packet: the packet. The function changes it.
func correct(p *avcodec.Parameters, packet []byte) {
	const mostTests, headerBits = 100, 64
	made, err := newDecoder(p, nil)
	if err != nil {
		return
	}
	d, random := made.(*decoder), lfg.New(uint32(packet[0]))
	r := bitio.NewReader(packet)
	for i := range min(d.frames, len(packet)/d.frameSize) * len(d.blocks) {
		b, start := &d.blocks[i%len(d.blocks)], r.Position()
		saved := slices.Clone(b.channels)
		state := *b
		for range mostTests {
			if d.readBlock(b, &r) {
				break
			}
			*b = state
			copy(b.channels, saved)
			r.SetPosition(start)
			for k := start / 8; k < min(start+headerBits, 8*len(packet))/8; k++ {
				packet[k] = byte(random.Next())
			}
			if packet[min(start/8, len(packet)-1)]&3 != 0 { // The highest frequencies often have an extension.
				packet[min(start/8, len(packet)-1)] &= 0x2f
			}
		}
		r.Align()
	}
}

// TestDecoders compares the samples with the samples of the C version.
func TestDecoders(t *testing.T) { codectest.CheckList(t, decoders, correct) }

// FuzzDecoders gives random packets to the decoders.
func FuzzDecoders(f *testing.F) { codectest.FuzzList(f, decoders) }

// BenchmarkDecoders measures the speed of each decoder.
func BenchmarkDecoders(b *testing.B) { codectest.BenchmarkDecoders(b, decoders, correct) }
