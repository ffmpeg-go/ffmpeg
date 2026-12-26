// The muxer for the files of portable players of Sony
// Copyright (c) 2011 Michael Karcher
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

// Ported to Go from libavformat/omaenc.c in FFmpeg 9.1.

package oma

import (
	"fmt"
	"slices"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/id3"
	"github.com/avsuite-go/ffmpeg/internal/audiofile"
)

func init() {
	audiofile.RegisterMuxer(avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "oma", LongName: "Sony OpenMG audio", Extensions: []string{"oma"}},
		AudioCodec: "atrac3", Tags: codecs, NoTimestamps: true,
	}, create)
}

// create prepares the muxer.
//
// Parameters:
//   - f: the file.
func create(f *audiofile.NewFile) error {
	s := f.Stream
	rate := slices.Index(rates[:], s.SampleRate)
	if rate < 0 || s.SampleRate == 0 {
		return fmt.Errorf("the format does not support the sample rate %d", s.SampleRate)
	}
	fields := s.Tag<<24 | uint32(rate)<<13
	switch s.Tag {
	case atrac3:
		if s.Layout.Channels != 2 {
			return fmt.Errorf("the format supports ATRAC3 only with 2 channels, but the stream has %d", s.Layout.Channels)
		}
		joint := false
		switch len(s.Extradata) {
		case 14: // The extradata of a WAV file.
			joint = s.Extradata[6] != 0
		case 10: // The extradata of a RealMedia file.
			joint = s.Extradata[8] == 0x12
		default:
			return fmt.Errorf("the extradata of ATRAC3 has %d bytes, but it must have 10 or 14", len(s.Extradata))
		}
		if joint {
			fields |= 1 << 17
		}
		fields |= uint32(s.BlockAlign / 8)
	case atrac3Plus:
		fields |= uint32(s.Layout.Channels)<<10 | uint32(s.BlockAlign/8-1)
	default:
		return fmt.Errorf("the muxer does not support the codec %s", s.ID)
	}
	tag := id3.NewWriter(3, tagMagic)
	if err := tag.AddMetadata(f.Out); err != nil {
		return err
	}
	f.Header = func() {
		f.Write(tag.Finish(f.Out.HeaderPadding))
		f.WriteString("EA3\x00")
		f.Byte(0)
		f.Byte(headerSize)
		f.Uint16(0xFFFF) // The file is not encrypted.
		f.Zeros(24)
		f.Big32(fields)
		f.Zeros(headerSize - 36)
	}
	return nil
}
