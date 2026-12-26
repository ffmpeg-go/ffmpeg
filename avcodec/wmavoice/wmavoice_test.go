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

package wmavoice

import (
	_ "embed"
	"math/bits"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

//go:embed testdata/decoders.txt
var decoders string

// correct writes a header that tells the decoder to find some superframes. All other bits stay random.
//
// Parameters:
//   - p: the format of the stream.
//   - packet: the packet. The function changes it.
func correct(p *avcodec.Parameters, packet []byte) {
	r := bitio.NewReader(packet)
	d := decoder{countBits: 3 + bits.Len(uint(p.BlockAlign-1))}
	w := bitio.NewWriter(nil)
	w.Bits(5, r.Bits(5))
	w.Bits(6, 2+r.Bits(6)%8)
	rest := int(r.Bits(d.countBits)) % 200
	w.Bits(d.countBits, uint32(rest))
	r.Skip(4)
	for size := 8*len(packet) - 8; r.Position() < size; {
		count := min(size-r.Position(), 24)
		if rest > 0 {
			count = min(count, rest)
		}
		w.Bits(count, r.Bits(count))
		if rest -= count; rest == 0 { // The start of the first superframe.
			w.Bits(2, 2)
		}
	}
	copy(packet, w.Bytes())
}

// TestDecoders compares the samples with the samples of the C version.
func TestDecoders(t *testing.T) { codectest.CheckList(t, decoders, correct) }

// FuzzDecoders gives random packets to the decoders.
func FuzzDecoders(f *testing.F) { codectest.FuzzList(f, decoders) }

// BenchmarkDecoders measures the speed of each decoder.
func BenchmarkDecoders(b *testing.B) { codectest.BenchmarkDecoders(b, decoders, correct) }
