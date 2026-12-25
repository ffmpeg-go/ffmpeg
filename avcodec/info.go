// Information about codecs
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

// Ported to Go from libavcodec/codec_desc.h and libavcodec/codec_desc.c in FFmpeg 9.1.

package avcodec

// CodecProperty is a set of properties of a codec. The values can be combined.
type CodecProperty int

// These are the values of [CodecProperty].
const (
	IntraOnly      CodecProperty = 1 << iota // Each packet is independent from the other packets.
	Lossy                                    // The codec can lose information.
	Lossless                                 // The codec can keep all information.
	Reorder                                  // The order of the packets can be different from the order of the frames.
	Fields                                   // A packet can contain one field of an interlaced picture.
	Enhancement                              // The stream improves a different stream.
	BitmapSubtitle                           // The subtitles are images.
	TextSubtitle                             // The subtitles are text.
)

// CodecInfo describes a codec. It does not depend on the decoders and encoders of the port.
type CodecInfo struct {
	ID         ID
	Type       MediaType
	LongName   string
	Properties CodecProperty
	MIMETypes  []string

	profiles map[int]string
}

// infoByID contains the elements of codecInfos.
var infoByID = map[ID]*CodecInfo{}

func init() {
	for i := range codecInfos {
		infoByID[codecInfos[i].ID] = &codecInfos[i]
	}
}

// unknownCodec is the information about a codec that is not in the table.
var unknownCodec = CodecInfo{ID: None}

// Info returns the information about a codec. The type is [Unknown] if FFmpeg does not have the codec.
func (id ID) Info() *CodecInfo {
	if info := infoByID[id]; info != nil {
		return info
	}
	return &unknownCodec
}

// CodecInfos returns the information about all codecs, in the order of FFmpeg.
func CodecInfos() []CodecInfo { return codecInfos }

// Has tells if a codec has a property.
//
// Parameters:
//   - p: the property.
func (id ID) Has(p CodecProperty) bool { return id.Info().Properties&p != 0 }

// IsIntraOnly tells if a decoder can start with each packet of the codec.
func (id ID) IsIntraOnly() bool {
	info := id.Info()
	switch {
	case info == &unknownCodec:
		return false
	case info.Type == Video || info.Type == Audio:
		return info.Properties&IntraOnly != 0
	}
	return true
}

// ProfileName returns the name of a profile of a codec, or an empty text if it is not known.
//
// Parameters:
//   - profile: the profile.
func (id ID) ProfileName(profile Grade) string {
	if !profile.known {
		return ""
	}
	return id.Info().profiles[profile.number]
}
