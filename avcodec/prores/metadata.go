// Bitstream filter prores_metadata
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

// Ported to Go from libavcodec/bsf/prores_metadata.c in FFmpeg 9.1.

// Package prores contains the decoders for Apple ProRes and ProRes RAW, and the filter that changes the colors in the headers.
package prores

import (
	"fmt"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avcodec.RegisterBitstreamFilter(&avcodec.BitstreamFilterDescriptor{
		Name: "prores_metadata", New: newMetadata, Codecs: []avcodec.ID{avcodec.ProRes},
		Options: []string{"color_primaries", "color_trc", "colorspace"},
	})
}

// These are special values of the options.
const (
	keepColor    = -1
	unknownColor = 0
	mostTransfer = 18 // The highest code for transfer characteristics.
)

// newMetadata makes the filter prores_metadata.
//
// Parameters:
//   - options: refer to [avcodec.BitstreamFilterDescriptor].
func newMetadata(_ *avcodec.BitstreamFormat, options *avutil.Options) (avcodec.BitstreamFilter, error) {
	const (
		tag          = "icpf"
		tagPosition  = 4
		framePart    = 8  // The position of the header of the frame.
		leastSize    = 28 // The number of bytes that the header has.
		colorsInPart = framePart + 14
	)
	colors := [...]int{
		avutil.Choice(options, "color_primaries", keepColor, map[string]int{
			"auto": keepColor, "unknown": unknownColor, "bt709": 1, "bt470bg": 5, "smpte170m": 6, "bt2020": 9, "smpte431": 11, "smpte432": 12,
		}),
		options.NamedInt("color_trc", keepColor, keepColor, mostTransfer, map[string]int{
			"auto": keepColor, "unknown": unknownColor, "bt709": 1, "smpte2084": 16, "arib-std-b67": 18,
		}),
		avutil.Choice(options, "colorspace", keepColor, map[string]int{
			"auto": keepColor, "unknown": unknownColor, "bt709": 1, "smpte170m": 6, "bt2020nc": 9,
		}),
	}
	return avcodec.PacketFilter(func(p *avcodec.Packet) error {
		if len(p.Data) < leastSize || string(p.Data[tagPosition:framePart]) != tag ||
			int(p.Data[framePart])<<8|int(p.Data[framePart+1]) < leastSize {
			return fmt.Errorf("the packet is not a correct ProRes frame: %w", avutil.ErrInvalidData)
		}
		p.SetBuffer(nil, slices.Clone(p.Data))
		for i, v := range colors {
			if v != keepColor {
				p.Data[colorsInPart+i] = byte(v)
			}
		}
		return nil
	}), nil
}
