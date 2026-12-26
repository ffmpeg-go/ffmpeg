// Copyright (c) 2001 Fabrice Bellard
// Copyright (c) 2002-2004 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/h263dec.c, libavcodec/flvdec.c and libavcodec/intelh263dec.c in FFmpeg 9.1.

// Package mpegdec decodes H.263 and the video formats that are similar to it: MPEG-4 part 2, the MPEG-4 of Microsoft, Windows Media
// Video 7 and 8, Flash video, RealVideo 1 and 2, and H.261.
//
// All these formats have macroblocks with motion vectors and a cosine transform. The type decoder has the parts that are common. The
// type of each format embeds it and replaces the methods of the interface format.
package mpegdec

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	for _, d := range []struct {
		name, longName string
		id             avcodec.ID
		open           func(*avcodec.Parameters, *avutil.Options) (avcodec.Decoder, error)
	}{
		{"flv", "FLV / Sorenson Spark / Sorenson H.263 (Flash Video)", avcodec.FLV1, openFlash},
		{"h261", "H.261", avcodec.H261, openH261},
		{"h263", "H.263 / H.263-1996, H.263+ / H.263-1998 / H.263 version 2", avcodec.H263, openH263},
		{"h263i", "Intel H.263", "h263i", openIntel},
		{"h263p", "H.263 / H.263-1996, H.263+ / H.263-1998 / H.263 version 2", avcodec.H263P, openH263},
		{"mpeg4", "MPEG-4 part 2", avcodec.MPEG4, openMPEG4},
		{"msmpeg4v1", "MPEG-4 part 2 Microsoft variant version 1", "msmpeg4v1", openMicrosoft(versionMS1)},
		{"msmpeg4v2", "MPEG-4 part 2 Microsoft variant version 2", avcodec.MSMPEG4V2, openMicrosoft(versionMS2)},
		{"msmpeg4", "MPEG-4 part 2 Microsoft variant version 3", avcodec.MSMPEG4V3, openMicrosoft(versionMS3)},
		{"rv10", "RealVideo 1.0", avcodec.RV10, openReal},
		{"rv20", "RealVideo 2.0", avcodec.RV20, openReal},
		{"wmv1", "Windows Media Video 7", avcodec.WMV1, openMicrosoft(versionWMV7)},
		{"wmv2", "Windows Media Video 8", avcodec.WMV2, openWMV8},
	} {
		avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{
			Descriptor: avcodec.Descriptor{Name: d.name, LongName: d.longName, ID: d.id, Type: avcodec.Video},
			New:        d.open,
		})
	}
}
