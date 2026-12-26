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

package adpcm_test

import (
	_ "embed"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	_ "github.com/avsuite-go/ffmpeg/gpl/adpcm"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

// correct changes the header of a block so that the decoder accepts it.
//
// Parameters:
//   - p: the format of the stream.
//   - b: the block.
func correct(p *avcodec.Parameters, b []byte) {
	switch p.ID {
	case "adpcm_ima_pda", "adpcm_ima_magix":
		for c := range p.Layout.Channels {
			b[4*c+2] %= 89
			if p.ID == "adpcm_ima_magix" {
				b[4*c+3] = 0
			}
		}
	case "adpcm_ima_hvqm2":
		b[0], b[1] = 0, b[1]&1
		b[4], b[5] = byte((len(b)-10)*2>>8), byte((len(b)-10)*2)
	case "adpcm_ima_hvqm4":
		b[0], b[1] = 0, 1+b[1]%3
	case "adpcm_psxc":
		for c := range p.Layout.Channels {
			b[c*((len(b)-1)/p.Layout.Channels+1)] %= 0x50
		}
	}
}

//go:embed testdata/decoders.txt
var decoders string

// TestDecoders compares the samples with the samples of the C version.
func TestDecoders(t *testing.T) { codectest.CheckList(t, decoders, correct) }

// FuzzDecoders gives random packets to all decoders.
func FuzzDecoders(f *testing.F) { codectest.FuzzList(f, decoders) }

// BenchmarkDecoders measures the speed of each decoder.
func BenchmarkDecoders(b *testing.B) { codectest.BenchmarkDecoders(b, decoders, correct) }
