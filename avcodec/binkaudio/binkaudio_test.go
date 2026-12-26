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

package binkaudio

import (
	_ "embed"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

//go:embed testdata/decoders.txt
var decoders string

// correct makes the first coefficients small in a file with the version 'b', because random bits can be infinite numbers.
//
// Parameters:
//   - p: the format of the stream.
//   - packet: the packet. The function changes it.
func correct(p *avcodec.Parameters, packet []byte) {
	if len(p.Extradata) >= 4 && p.Extradata[3] == 'b' {
		packet[sizeField+3], packet[sizeField+7] = 0x40, 0xc0
	}
}

// TestDecoders compares the samples with the samples of the C version.
func TestDecoders(t *testing.T) { codectest.CheckList(t, decoders, correct) }

// FuzzDecoders gives random packets to the decoders.
func FuzzDecoders(f *testing.F) { codectest.FuzzList(f, decoders) }

// BenchmarkDecoders measures the speed of each decoder.
func BenchmarkDecoders(b *testing.B) { codectest.BenchmarkDecoders(b, decoders, correct) }
