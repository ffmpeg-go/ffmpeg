// Bitstream filter that removes the extensions of E-AC-3
// Copyright (c) 2018 Paul B Mahol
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

// Ported to Go from libavcodec/bsf/eac3_core.c in FFmpeg 9.1.

package ac3

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avcodec.RegisterBitstreamFilter(&avcodec.BitstreamFilterDescriptor{
		Name: "eac3_core", Codecs: []avcodec.ID{avcodec.EAC3}, New: newCoreFilter,
	})
}

// newCoreFilter makes a filter that keeps only the independent frame of each packet.
//
// Parameters:
//   - format: refer to [avcodec.BitstreamFilterDescriptor].
func newCoreFilter(format *avcodec.BitstreamFormat, _ *avutil.Options) (avcodec.BitstreamFilter, error) {
	format.Profile = avcodec.Grade{}
	return avcodec.PacketFilter(func(p *avcodec.Packet) error {
		h, err := ParseHeader(p.Data)
		if err != nil {
			return err
		}
		if h.FrameType == Dependent {
			p.Data = p.Data[min(h.FrameSize, len(p.Data)):]
			if len(p.Data) == 0 {
				return nil
			}
			next, err := ParseHeader(p.Data)
			if err != nil {
				return err
			}
			if next.FrameType == Dependent {
				p.Data = nil
			}
			return nil
		}
		p.Data = p.Data[:min(h.FrameSize, len(p.Data))]
		return nil
	}), nil
}
