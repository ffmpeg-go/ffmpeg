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

package isom

import (
	"encoding/binary"
	"fmt"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/av1"
	"github.com/avsuite-go/ffmpeg/avcodec/lcevc"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// simpleCodecStrings contains the names of the codecs that have only one name.
var simpleCodecStrings = map[avcodec.ID]string{
	avcodec.VP8: "vp8", avcodec.Vorbis: "vorbis", avcodec.Opus: "opus", avcodec.FLAC: "flac", avcodec.MPEG4: "mp4v.20",
	"mp2": "mp4a.40.33", avcodec.MP3: "mp4a.40.34", avcodec.AC3: "ac-3", avcodec.EAC3: "ec-3",
}

// codecStrings contains the functions for the codecs whose name depends on the extradata.
var codecStrings = map[avcodec.ID]func(p *avcodec.Parameters) string{
	avcodec.H264: h264String,
	avcodec.HEVC: hevcString,
	avcodec.AV1:  av1String,
	avcodec.AAC:  aacString,
	"lcevc":      lcevcString,
}

// CodecString returns the name of a codec in the format of RFC 6381, such as "avc1.64001f". Web pages use it to tell a
// browser which decoder is necessary. The result is empty if there is no such name.
//
// Parameters:
//   - p: the format of the stream.
//   - frameRate: the frame rate, or zero if it is not known.
func CodecString(p *avcodec.Parameters, frameRate avutil.Rational) string {
	if p.ID == avcodec.VP9 {
		f, err := FindVP9Features(p, nil, frameRate)
		if err != nil {
			return "vp9"
		}
		return fmt.Sprintf("vp09.%02d.%02d.%02d", f.Profile, f.Level, f.BitDepth)
	}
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

// hevcString returns the name for HEVC. As in FFmpeg, there is a name only for a file with the tag hvc1 and an extradata
// with start codes. For the parameter, refer to CodecString.
func hevcString(p *avcodec.Parameters) string {
	const sequenceParameters, headerSize = 33, 2
	if p.Tag != avformat.MakeTag("hvc1") {
		return ""
	}
	for unit := range nal.Units(p.Extradata) {
		if len(unit) < headerSize || unit[0]>>1&0x3F != sequenceParameters {
			continue
		}
		data := nal.Payload(unit, headerSize)[headerSize:]
		if len(data) < 13 {
			return ""
		}
		tier := 'L'
		if data[1]&0x20 != 0 {
			tier = 'H'
		}
		// The name has the bits of the compatible profiles from the last to the first.
		compatible := bits.Reverse32(binary.BigEndian.Uint32(data[2:]))
		name := fmt.Sprintf("hvc1.%d.%x.%c%d.%02x", data[1]&0x1F, compatible, tier, data[12], data[6])
		if constraints := data[7] >> 4; constraints != 0 {
			name += fmt.Sprintf(".%x", constraints)
		}
		return name
	}
	return ""
}

// av1String returns the name for AV1. For the parameter, refer to CodecString.
func av1String(p *avcodec.Parameters) string {
	data := p.Extradata
	if len(data) > 4 && data[0] == 0x81 {
		data = data[4:] // The units are after the first bytes of the configuration record.
	}
	s, err := av1.FindSequence(data)
	if err != nil {
		return ""
	}
	name := fmt.Sprintf("av01.%d.%02d%c.%02d", s.Profile, s.Level, "MH"[s.Tier], s.BitDepth)
	if s.HasColor {
		name += fmt.Sprintf(".%d.%d%d%d.%02d.%02d.%02d.%d", number(s.Monochrome), number(s.HalfWidth), number(s.HalfHeight),
			s.SamplePosition, avutil.ColorCode(s.Primaries), avutil.ColorCode(s.Transfer), avutil.ColorCode(s.Space), number(s.FullRange))
	}
	return name
}

// number returns 1 for true and 0 for false.
func number(flag bool) int {
	if flag {
		return 1
	}
	return 0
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
