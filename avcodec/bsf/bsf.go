// Bitstream filters for all codecs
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

// Ported to Go from libavcodec/bsf/null.c in FFmpeg 9.1.

// Package bsf contains the general bitstream filters and the filters for subtitles.
package bsf

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() { registerSimple("null", func(*avcodec.Packet) error { return nil }) }

// register adds a filter.
//
// Parameters:
//   - name, options, create, codecs: refer to [avcodec.BitstreamFilterDescriptor].
func register(name string, options []string, create func(*avcodec.BitstreamFormat, *avutil.Options) (avcodec.BitstreamFilter, error),
	codecs ...avcodec.ID) {
	avcodec.RegisterBitstreamFilter(&avcodec.BitstreamFilterDescriptor{Name: name, Options: options, New: create, Codecs: codecs})
}

// registerSimple adds a filter that has no options and no state.
//
// Parameters:
//   - name: the name of the filter.
//   - filter: changes a packet.
func registerSimple(name string, filter avcodec.PacketFilter) {
	register(name, nil, func(*avcodec.BitstreamFormat, *avutil.Options) (avcodec.BitstreamFilter, error) { return filter, nil })
}
