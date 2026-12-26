// Copyright (c) 2006-2007 Konstantin Shishkov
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

// Ported to Go from libavcodec/vc1dec.c in FFmpeg 9.1.

package vc1

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	for _, d := range []struct {
		name, longName    string
		id                avcodec.ID
		hasUnits, isImage bool
	}{
		{"vc1", "SMPTE VC-1", avcodec.VC1, true, false},
		{"wmv3", "Windows Media Video 9", "wmv3", false, false},
		{"vc1image", "Windows Media Video 9 Image v2", "vc1image", true, true},
		{"wmv3image", "Windows Media Video 9 Image", "wmv3image", false, true},
	} {
		avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{
			Descriptor: avcodec.Descriptor{Name: d.name, LongName: d.longName, ID: d.id, Type: avcodec.Video},
			New: func(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
				return open(stream, d.hasUnits, d.isImage)
			},
		})
	}
}
