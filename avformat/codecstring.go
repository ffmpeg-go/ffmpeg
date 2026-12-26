// Codec names for web pages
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

// Ported to Go from libavformat/codecstring.c in FFmpeg 9.1.

package avformat

import (
	"encoding/binary"
	"fmt"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avcodec/lcevc"
)

// simpleCodecStrings contains the names of the codecs that have only one name.
var simpleCodecStrings = map[avcodec.ID]string{
	avcodec.VP8: "vp8", avcodec.Vorbis: "vorbis", avcodec.Opus: "opus", avcodec.FLAC: "flac", avcodec.MPEG4: "mp4v.20",
	"mp2": "mp4a.40.33", avcodec.MP3: "mp4a.40.34", avcodec.AC3: "ac-3", avcodec.EAC3: "ec-3",
}

// codecStrings contains the functions for the codecs whose name depends on the extradata.
var codecStrings = map[avcodec.ID]func(p *avcodec.Parameters) string{
	avcodec.H264: h264String,
	avcodec.AAC:  aacString,
	"lcevc":      lcevcString,
}

// CodecString returns the name of a codec in the format of RFC 6381, such as "avc1.64001f". Web pages use it to tell a
// browser which decoder is necessary. The result is empty if there is no such name.
//
// Parameters:
//   - p: the format of the stream.
func CodecString(p *avcodec.Parameters) string {
	if name := codecStrings[p.ID]; name != nil {
		return name(p)
	}
	return simpleCodecStrings[p.ID]
}

// h264String returns the name for H.264. For the parameter, refer to CodecString.
func h264String(p *avcodec.Parameters) string {
	data := p.Extradata
	if len(data) < 4 {
		return ""
	}
	const sequenceParameters = 7
	switch {
	case len(data) >= 8 && binary.BigEndian.Uint32(data) == 1 && data[4]&0x1F == sequenceParameters:
		data = data[5:]
	case len(data) >= 7 && binary.BigEndian.Uint32(data)>>8 == 1 && data[3]&0x1F == sequenceParameters:
		data = data[4:]
	case data[0] == 1:
		data = data[1:]
	default:
		return ""
	}
	return fmt.Sprintf("avc1.%02x%02x%02x", data[0], data[1], data[2])
}

// lcevcString returns the name for LCEVC. For the parameter, refer to CodecString.
func lcevcString(p *avcodec.Parameters) string {
	profile, level, err := lcevc.ReadGrade(p.Extradata)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("lvc1.vprf%d.vlev%d", profile, level)
}

// aacString returns the name for AAC. For the parameter, refer to CodecString.
func aacString(p *avcodec.Parameters) string {
	kind := p.Profile.Or(1) + 1
	if len(p.Extradata) >= 2 {
		if kind = int(p.Extradata[0] >> 3); kind == 31 {
			kind = int(binary.BigEndian.Uint16(p.Extradata)>>5&0x3F) + 32
		}
	}
	return fmt.Sprintf("mp4a.40.%d", kind)
}
