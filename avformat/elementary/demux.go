// Demuxers for video streams without a container
// Copyright (c) 2001 Fabrice Bellard
// Copyright (c) 2005 Alex Beregszaszi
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

// Ported to Go from libavformat/rawdec.c in FFmpeg 9.1.

// Package elementary reads and writes video streams, and reads DVB subtitles, without a container.
package elementary

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/raw"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// clock is the number of time units in a second. It is a multiple of most frame rates.
const clock = 1200000

func init() {
	options := append([]string{"framerate"}, raw.Options...)
	for _, d := range []struct {
		name, description string
		extensions        []string
		codec             avcodec.ID
		probe             func([]byte) int
		discontinuous     bool
	}{
		{name: "avs2", description: "raw AVS2-P2/IEEE1857.4", extensions: []string{"avs", "avs2"}, codec: "avs2", probe: probeAVS2},
		{name: "cavsvideo", description: "raw Chinese AVS (Audio Video Standard)", extensions: []string{"avs"}, codec: "cavs", probe: probeCAVS},
		{name: "dirac", description: "raw Dirac", codec: "dirac", probe: probeDirac},
		{name: "dnxhd", description: "raw DNxHD (SMPTE VC-3)", codec: "dnxhd", probe: probeDNxHD},
		{name: "h261", description: "raw H.261", extensions: []string{"h261"}, codec: avcodec.H261, probe: probeH261},
		{name: "h263", description: "raw H.263", codec: avcodec.H263, probe: probeH263},
		{
			name: "h264", description: "raw H.264 video", extensions: []string{"h26l", "h264", "264", "avc"},
			codec: avcodec.H264, probe: probeH264,
		},
		{
			name: "hevc", description: "raw HEVC video", extensions: []string{"hevc", "h265", "265"},
			codec: avcodec.HEVC, probe: probeHEVC,
		},
		{
			name: "vvc", description: "raw H.266/VVC video", extensions: []string{"h266", "266", "vvc"},
			codec: avcodec.VVC, probe: probeVVC,
		},
		{
			name: "m4v", description: "raw MPEG-4 video", extensions: []string{"m4v"},
			codec: avcodec.MPEG4, probe: probeMPEG4, discontinuous: true,
		},
		{
			name: "mjpeg", description: "raw MJPEG video", extensions: []string{"mjpg", "mjpeg", "mpo"},
			codec: avcodec.MJPEG, probe: probeMJPEG,
		},
		{
			name: "mjpeg_2000", description: "raw MJPEG 2000 video", extensions: []string{"j2k"},
			codec: "jpeg2000", probe: probeMJPEG2000,
		},
		{name: "mpegvideo", description: "raw MPEG video", codec: avcodec.MPEG1Video, probe: probeMPEG},
		{name: "vc1", description: "raw VC-1", extensions: []string{"vc1"}, codec: avcodec.VC1, probe: probeVC1},
	} {
		avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
			Descriptor: avformat.Descriptor{Name: d.name, LongName: d.description, Extensions: d.extensions, Options: options},
			Probe:      d.probe, NoTimestamps: true, GenericIndex: true, Discontinuous: d.discontinuous, Open: opener(d.codec),
		})
	}
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "avs3", LongName: "raw AVS3-P2/IEEE1857.10", Extensions: []string{"avs3"}, Options: options},
		ProbeFile:  probeAVS3, NoTimestamps: true, GenericIndex: true, Open: opener("avs3"),
	})
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "data", LongName: "raw data", Options: raw.Options}, NoTimestamps: true, Open: openData,
	})
}

// opener returns the function that makes a demuxer for a codec.
//
// Parameters:
//   - codec: the codec.
func opener(codec avcodec.ID) func(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	return func(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
		rate := avutil.Option(options, "framerate", avutil.Rational{Num: 25, Den: 1}, avutil.ParseFrameRate)
		s := in.AddStream(avcodec.Parameters{Type: avcodec.Video, ID: codec}, avutil.Rational{Num: 1, Den: clock})
		s.AverageRate = rate
		return raw.New(in, s, options), options.Err()
	}
}

// openData makes a demuxer for a file with data that the program does not know.
//
// Parameters:
//   - in: the input.
//   - options: the private options.
func openData(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	s := in.AddStream(avcodec.Parameters{Type: avcodec.Data}, avutil.Rational{Num: 1, Den: 90000})
	s.Start = 0
	demuxer := raw.New(in, s, options)
	s.Parsing = avformat.ParseNone
	return demuxer, options.Err()
}
