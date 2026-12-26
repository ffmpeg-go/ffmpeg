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

package on2avc

import (
	_ "embed"
	"encoding/binary"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

//go:embed testdata/decoders.txt
var decoders string

// set replaces bits.
//
// Parameters:
//   - data: the data.
//   - start: the position of the first bit.
//   - n: the number of bits.
//   - v: the new value.
func set(data []byte, start, n, v int) {
	for i := range n {
		if p := start + i; p < 8*len(data) {
			data[p/8] = data[p/8]&^(0x80>>(p%8)) | byte(v>>(n-1-i)&1)<<(7-p%8)
		}
	}
}

// correct changes a packet so that it contains one frame with correct numbers of bands. The codebooks are not changed.
//
// Parameters:
//   - p: the format of the stream.
//   - packet: the packet.
func correct(p *avcodec.Parameters, packet []byte) {
	binary.LittleEndian.PutUint16(packet, uint16(len(packet)-2))
	data := packet[2:]
	data[0] &= 0x7f
	decoderOf, err := newDecoder(p, nil)
	if err != nil {
		return
	}
	d, r := decoderOf.(*decoder), bitio.NewReader(data)
	r.Skip(1)
	d.readWindow(&r)
	d.readJoint(&r)
	for c := range d.Channels() {
		bits, longest := 5, 8
		if d.window == windowShort {
			bits, longest = 3, 4
		}
		for start, bands := r.Position(), (len(d.bands)-1)*d.windows; bands > 0; start += 4 + bits {
			count := min(longest, bands)
			set(data, start+4, bits, count-1)
			bands -= count
		}
		d.readChannel(&r, &d.channels[c].coefficients)
	}
}

// TestDecoders compares the samples with the samples of the C version.
func TestDecoders(t *testing.T) { codectest.CheckList(t, decoders, correct) }

// FuzzDecoders gives random packets to the decoders.
func FuzzDecoders(f *testing.F) { codectest.FuzzList(f, decoders) }

// BenchmarkDecoders measures the speed of each decoder.
func BenchmarkDecoders(b *testing.B) { codectest.BenchmarkDecoders(b, decoders, correct) }
