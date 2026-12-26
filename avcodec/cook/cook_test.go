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

package cook

import (
	_ "embed"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

//go:embed testdata/decoders.txt
var decoders string

// correct gives valid sizes to the parts, and removes the changes of the volume from most packets. All other bits stay random.
//
// Parameters:
//   - p: the format of the stream.
//   - packet: the packet. The function changes it.
func correct(p *avcodec.Parameters, packet []byte) {
	key := [4]byte{0x37, 0xc5, 0x11, 0xf2}
	if p.Layout.Channels > 2 { // The sizes of the parts after the first one.
		copy(packet[len(packet)-3:], []byte{90, 80, 70})
	}
	if packet[1]&3 != 0 {
		packet[0] = packet[0]&0x7f ^ key[0]
	}
}

// TestParser makes sure that the parser finds the duration of a packet.
func TestParser(t *testing.T) {
	stream := &avcodec.Parameters{ID: id, Extradata: []byte{1, 0, 0, 3, 8, 0, 0, 32}, Layout: avutil.DefaultLayout(2)}
	p := avcodec.NewParser(id)
	frame, used := p.Parse(stream, make([]byte, 100), avutil.NoTimestamp, avutil.NoTimestamp, -1)
	if len(frame) != 100 || used != 100 || p.Duration != 1024 {
		t.Fatalf("The parser gives %d of %d bytes and a duration of %d.", len(frame), used, p.Duration)
	}
}

// TestDecoders compares the samples with the samples of the C version.
func TestDecoders(t *testing.T) { codectest.CheckList(t, decoders, correct) }

// FuzzDecoders gives random packets to the decoders.
func FuzzDecoders(f *testing.F) { codectest.FuzzList(f, decoders) }

// BenchmarkDecoders measures the speed of each decoder.
func BenchmarkDecoders(b *testing.B) { codectest.BenchmarkDecoders(b, decoders, correct) }
