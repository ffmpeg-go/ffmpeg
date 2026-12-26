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
	"encoding/binary"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	_ "github.com/avsuite-go/ffmpeg/avcodec/adpcm"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

// correct changes the header of a block so that the decoder accepts it.
//
// Parameters:
//   - p: the format of the stream.
//   - b: the block.
func correct(p *avcodec.Parameters, b []byte) {
	channels, le := p.Layout.Channels, binary.LittleEndian
	for c := range channels {
		switch p.ID {
		case "adpcm_ima_acorn", "adpcm_ima_wav", "adpcm_citrix", "adpcm_ima_smjpeg":
			b[4*c+2] %= 89
		case "adpcm_ima_xbox", "adpcm_ima_dk4", "adpcm_ima_iss":
			b[4*c+2], b[4*c+3] = b[4*c+2]%89, 0
		case "adpcm_4xm":
			i := 2 * (channels + c)
			b[i], b[i+1] = b[i]%89, 0
		case "adpcm_ima_moflex", "adpcm_ima_rad":
			b[4*c], b[4*c+1] = b[4*c]%89, 0
		case "adpcm_ima_amv":
			b[2] %= 89
			le.PutUint32(b[4:], uint32(len(b)-8)*2-1)
		case "adpcm_ima_dk3":
			b[14], b[15] = b[14]%89, b[15]%89
		case "adpcm_ima_qt":
			i := 34*c + 1
			b[i] = b[i]&0x80 | b[i]&0x7F%89
		case "adpcm_ms":
			i := c
			if channels > 2 {
				i = c * len(b) / channels
			}
			b[i] %= 7
		case "adpcm_ima_ea_eacs":
			le.PutUint32(b, uint32(len(b)-4-8*channels)*2/uint32(channels))
			le.PutUint32(b[4+4*c:], uint32(b[4+4*c]%89))
			le.PutUint32(b[4+4*(channels+c):], uint32(int8(b[8]))*300)
		case "adpcm_ea":
			le.PutUint32(b, uint32(len(b)-12)/15/uint32(channels)*28)
		case "adpcm_ea_r1", "adpcm_ea_r2", "adpcm_ea_r3":
			order := binary.ByteOrder(le)
			header, one := 1, 15
			if p.ID == "adpcm_ea_r3" {
				order = binary.BigEndian
			}
			if p.ID == "adpcm_ea_r1" {
				header = 5
			}
			size := (len(b) - 4 - 4*channels) / channels
			blocks := (size - header + 1) / one
			order.PutUint32(b, uint32(blocks*28))
			order.PutUint32(b[4+4*c:], uint32(c*size))
			if p.ID != "adpcm_ea_r1" && b[60]&1 == 0 { // Start with a block that is not compressed.
				start := 4 + 4*channels + c*size
				b[start] = 0xEE
				order.PutUint32(b, uint32(blocks-4)*28)
			}
		case "adpcm_thp":
			binary.BigEndian.PutUint32(b[4:], uint32((len(b)-8-36*channels)/channels/8*14-3))
		case "adpcm_thp_le":
			le.PutUint32(b[4:], uint32((len(b)-8-36*channels)/channels/8*14-3))
		}
	}
	if p.ID == "adpcm_vima" {
		binary.BigEndian.PutUint32(b, uint32(len(b)/channels))
		b[4] %= 89
		if channels == 2 {
			b[4] = ^b[4] // The sign shows that there are two channels.
			b[7] %= 89
		}
		if len(b)%2 == 0 && b[11]&3 == 0 {
			copy(b[7:], "IMA4")
		}
	}
	if p.ID == "adpcm_psx" {
		for i := 0; i < len(b); i += 16 {
			b[i] %= 0x50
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
