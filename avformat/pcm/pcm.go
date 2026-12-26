// RAW PCM demuxers and muxers
// Copyright (c) 2002 Fabrice Bellard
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

// Ported to Go from libavformat/pcmdec.c and libavformat/pcmenc.c in FFmpeg 9.1.

// Package pcm contains the demuxers and muxers for files that have only PCM samples and no header.
package pcm

import (
	"errors"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// formats lists the file formats. The name of the codec is the name of the format after "pcm_".
//
// The extensions "sw" and "uw" are for the byte order of the machine in FFmpeg. In this port, they are always
// for little-endian samples. Thus a file has the same meaning on all machines.
var formats = []struct{ name, longName, extension string }{
	{"alaw", "PCM A-law", "al"},
	{"f32be", "PCM 32-bit floating-point big-endian", ""},
	{"f32le", "PCM 32-bit floating-point little-endian", ""},
	{"f64be", "PCM 64-bit floating-point big-endian", ""},
	{"f64le", "PCM 64-bit floating-point little-endian", ""},
	{"mulaw", "PCM mu-law", "ul"},
	{"s8", "PCM signed 8-bit", "sb"},
	{"s16be", "PCM signed 16-bit big-endian", ""},
	{"s16le", "PCM signed 16-bit little-endian", "sw"},
	{"s24be", "PCM signed 24-bit big-endian", ""},
	{"s24le", "PCM signed 24-bit little-endian", ""},
	{"s32be", "PCM signed 32-bit big-endian", ""},
	{"s32le", "PCM signed 32-bit little-endian", ""},
	{"u8", "PCM unsigned 8-bit", "ub"},
	{"u16be", "PCM unsigned 16-bit big-endian", ""},
	{"u16le", "PCM unsigned 16-bit little-endian", "uw"},
	{"u24be", "PCM unsigned 24-bit big-endian", ""},
	{"u24le", "PCM unsigned 24-bit little-endian", ""},
	{"u32be", "PCM unsigned 32-bit big-endian", ""},
	{"u32le", "PCM unsigned 32-bit little-endian", ""},
	{"vidc", "PCM Archimedes VIDC", ""},
}

func init() {
	for _, f := range formats {
		codec := avcodec.ID("pcm_" + f.name)
		d := avformat.Descriptor{Name: f.name, LongName: f.longName}
		if f.extension != "" {
			d.Extensions = []string{f.extension}
		}
		avformat.RegisterMuxer(&avformat.MuxerDescriptor{
			Descriptor: d, AudioCodec: codec, OnlyUsualCodecs: true, OneStreamPerType: true,
			NoTimestamps: true, New: avformat.NewRawMuxer,
		})
		d.Options = []string{"sample_rate", "ch_layout"}
		avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
			Descriptor: d, GenericIndex: true, NoTimestamps: true,
			Open: func(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
				return open(in, codec, options, 44100)
			},
		})
	}
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "sln", LongName: "Asterisk raw pcm", Extensions: []string{"sln"}, Options: []string{"sample_rate", "ch_layout"},
		},
		GenericIndex: true,
		Open: func(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
			return open(in, avcodec.PCMS16LE, options, 8000)
		},
	})
}

// open makes a demuxer. The options give the format of the samples, because the file has no header.
//
// Parameters:
//   - in: the input.
//   - codec: the codec of the samples.
//   - options: the private options.
//   - rate: the usual sample rate.
func open(in *avformat.Input, codec avcodec.ID, options *avutil.Options, rate int) (avformat.Demuxer, error) {
	p := avcodec.Parameters{Type: avcodec.Audio, ID: codec, BitsPerCodedSample: codec.BitsPerSample()}
	p.SampleRate = options.Int("sample_rate", rate, 0, math.MaxInt32)
	p.Layout = avutil.Option(options, "ch_layout", avutil.Mono, avutil.ParseLayout)
	if p.SampleRate == 0 {
		return nil, errors.New("the sample rate is zero")
	}
	p.BlockAlign = p.BitsPerCodedSample * p.Layout.Channels / 8
	p.BitRate = int64(p.BlockAlign) * 8 * int64(p.SampleRate)
	return avformat.NewPCMDemuxer(in, in.AddStream(p, avutil.Rational{Num: 1, Den: p.SampleRate})), nil
}
