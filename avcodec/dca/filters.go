// Copyright (C) 2015 foo86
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

// Ported to Go from libavcodec/bsf/dca_core.c in FFmpeg 9.1.

package dca

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avcodec.RegisterBitstreamFilter(&avcodec.BitstreamFilterDescriptor{
		Name: "dca_core", Codecs: []avcodec.ID{avcodec.DTS},
		New: func(format *avcodec.BitstreamFormat, _ *avutil.Options) (avcodec.BitstreamFilter, error) {
			format.Profile = avcodec.Grade{}
			return avcodec.PacketFilter(keepCore), nil
		},
	})
}

// keepCore removes all data after the core frame.
//
// Parameters:
//   - p: the packet.
func keepCore(p *avcodec.Packet) error {
	if len(p.Data) < 8 || binary.BigEndian.Uint32(p.Data) != syncCore {
		return nil
	}
	if size := int(binary.BigEndian.Uint32(p.Data[4:])>>4&0x3FFF) + 1; size <= len(p.Data) {
		p.Data = p.Data[:size]
	}
	return nil
}
