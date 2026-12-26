// Raw AC-3 and E-AC-3 files
// Copyright (c) 2007 Justin Ruggles <justin.ruggles@gmail.com>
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

// Ported to Go from libavformat/ac3dec.c and libavformat/rawenc.c in FFmpeg 9.1.

// Package ac3 contains the demuxers and the muxers for files that contain only frames of AC-3 or E-AC-3.
package ac3

import (
	"bytes"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/ac3"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/raw"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	register(avcodec.AC3, "raw AC-3", "ac3")
	register(avcodec.EAC3, "raw E-AC-3", "eac3", "ec3")
}

// register adds the demuxer and the muxer for a codec.
//
// Parameters:
//   - id: the codec. The formats have the same name.
//   - longName: the description of the formats.
//   - extensions: the extensions of the names of the files.
func register(id avcodec.ID, longName string, extensions ...string) {
	d := avformat.Descriptor{Name: string(id), LongName: longName, Extensions: extensions}
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: d, AudioCodec: id, OnlyUsualCodecs: true, OneStreamPerType: true, NoTimestamps: true, New: avformat.NewRawMuxer,
	})
	d.Options = raw.Options
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: d, GenericIndex: true,
		Probe: func(start []byte) int { return probe(start, id) },
		Open: func(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
			stream := in.AddStream(avcodec.Parameters{Type: avcodec.Audio, ID: id}, avutil.Rational{Num: 1, Den: 90000})
			stream.Start = 0
			return raw.New(in, stream, options), nil
		},
	})
}

// extraHeader is the start of a header that some files have before each frame.
var extraHeader = []byte{0x01, 0x10}

const extraHeaderSize = 16

// probe examines the start of a file.
//
// Parameters:
//   - start: the first bytes.
//   - id: the codec to find.
func probe(start []byte, id avcodec.ID) int {
	found := avcodec.AC3
	firstFrames, mostFrames := 0, 0
	for i := 0; i+1 < len(start); i++ {
		isSwapped := start[i] == 0x77 && start[i+1] == 0x0B
		if i > 0 && !isSwapped && !(start[i] == 0x0B && start[i+1] == 0x77) {
			continue
		}
		frames, isEnhanced := countFrames(start[i:], isSwapped)
		if isEnhanced {
			found = avcodec.EAC3
		}
		mostFrames = max(mostFrames, frames)
		if i == 0 {
			firstFrames = frames
		}
	}
	// The scores must agree with those of MP3, because both formats must not find MPEG program streams.
	switch {
	case found != id:
		return 0
	case firstFrames >= 7:
		return avformat.ProbeScoreExtension + 2
	case mostFrames > 200:
		return avformat.ProbeScoreExtension
	case mostFrames >= 4:
		return avformat.ProbeScoreExtension / 2
	case mostFrames >= 1:
		return 1
	}
	return 0
}

// countFrames counts the correct frames at the start of data.
//
// Parameters:
//   - data: the data.
//   - isSwapped: true if the two bytes of each pair are in the opposite order.
//
// The result isEnhanced tells if one of the frames is E-AC-3.
func countFrames(data []byte, isSwapped bool) (frames int, isEnhanced bool) {
	var buffer []byte
	for ; len(data) > 0; frames++ {
		if bytes.HasPrefix(data, extraHeader) {
			if len(data) < extraHeaderSize {
				break
			}
			data = data[extraHeaderSize:]
		}
		frame := data
		if isSwapped {
			buffer = ac3.SwapBytes(buffer, data[:min(len(data), 8)])
			frame = buffer
		}
		h, err := ac3.ParseHeader(frame[:min(len(frame), 32)])
		if err != nil || h.FrameSize > len(data) {
			break
		}
		frame = data[:h.FrameSize]
		if isSwapped {
			buffer = ac3.SwapBytes(buffer, frame)
			frame = buffer
		}
		if !ac3.CheckFrame(frame) {
			break
		}
		isEnhanced = isEnhanced || h.IsEnhanced()
		data = data[h.FrameSize:]
	}
	return frames, isEnhanced
}
