// Bitstream filter dv_error_marker
//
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

// Ported to Go from libavcodec/bsf/dv_error_marker.c and libavutil/colorspace.h in FFmpeg 9.1.

// Package dv contains the parts of the codec DV that the program needs without a decoder.
package dv

import (
	"bytes"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avcodec.RegisterBitstreamFilter(&avcodec.BitstreamFilterDescriptor{
		Name: "dv_error_marker", New: newErrorMarker, Codecs: []avcodec.ID{"dvvideo"}, Options: []string{"color", "sta"},
	})
}

const (
	blockSize    = 80
	headerSize   = 4 // The number of bytes before the macroblock. The state of the errors is in the last one.
	videoSection = 9 // The type of a block with a macroblock.
)

// macroblock returns a macroblock with only one color.
//
// Parameters:
//   - rgba: the color.
func macroblock(rgba [4]uint8) []byte {
	const (
		rounding = 512
		shift    = 10
		end4x4   = 0x06 // The end of the block, for a block with 4 classes.
		endClass = 0x16
	)
	r, g, b := int(rgba[0]), int(rgba[1]), int(rgba[2])
	// These are the values with 10 bits of the JPEG matrix. The decoder adds 128 to the brightness.
	luma := byte(min((306*r+601*g+117*b+rounding)>>shift, 255) + 128)
	red := byte((512*r - 429*g - 83*b + rounding - 1) >> shift)
	blue := byte((-173*r - 339*g + 512*b + rounding - 1) >> shift)

	data := bytes.Repeat([]byte{0xFF}, blockSize-headerSize)
	set := func(position int, value, end byte) { data[position], data[position+1] = value, end }
	// The first layout is for 25 Mbit/s, and the second one for 50 and 100 Mbit/s.
	for _, layout := range []struct {
		lumaStep  int
		red, blue []int
	}{
		{14, []int{56}, []int{66}},
		{10, []int{40, 50}, []int{60, 68}},
	} {
		for i := range 4 {
			set(i*layout.lumaStep, luma, end4x4)
		}
		for _, position := range layout.red {
			set(position, red, endClass)
		}
		for _, position := range layout.blue {
			set(position, blue, endClass)
		}
	}
	return data
}

// states contains the bits for the states of the errors in a macroblock.
var states = map[string]int{
	"ok": 0x0001, "Aa": 0x0004, "Ba": 0x0010, "Ca": 0x0040, "erri": 0x0080, "erru": 0x8000, "err": 0x8080, "Ab": 0x0400, "Bb": 0x1000,
	"Cb": 0x4000, "A": 0x0404, "B": 0x1010, "C": 0x4040, "a": 0x0054, "b": 0x5400, "res": 0x2B2A, "notok": 0xD4D4, "notres": 0xD4D5,
}

// newErrorMarker makes the filter dv_error_marker. It replaces the macroblocks that have errors with one color.
//
// Parameters:
//   - options: refer to [avcodec.BitstreamFilterDescriptor].
func newErrorMarker(_ *avcodec.BitstreamFormat, options *avutil.Options) (avcodec.BitstreamFilter, error) {
	const allErrors = 0xFFFE
	yellow := [4]uint8{255, 255, 0, 255}
	marked := macroblock(avutil.Option(options, "color", yellow, avutil.ParseColor))
	selected := avutil.Flags(options, "sta", allErrors, states)
	return avcodec.PacketFilter(func(p *avcodec.Packet) error {
		var data []byte // It is nil until the function changes the packet.
		for i := 0; i+blockSize <= len(p.Data); i += blockSize {
			if state := p.Data[i+headerSize-1] >> 4; p.Data[i]>>4 != videoSection || selected>>state&1 == 0 {
				continue
			}
			if data == nil {
				data = slices.Clone(p.Data)
			}
			copy(data[i+headerSize:], marked)
		}
		if data != nil {
			p.SetBuffer(nil, data)
		}
		return nil
	}), nil
}
