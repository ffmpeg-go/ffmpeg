// The demuxer and the muxer for IRCAM files
// Copyright (c) 2011 Carl Eugen Hoyos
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

// Ported to Go from libavformat/ircamdec.c, libavformat/ircamenc.c and libavformat/ircam.c in FFmpeg 9.1.

// Package ircam reads and writes the sound files of IRCAM, Berkeley and CARL, which contain uncompressed audio.
package ircam

import (
	"encoding/binary"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

const (
	headerSize   = 1024
	fieldsSize   = 16 // The part of the header that is not empty.
	mostChannels = 512
	magic        = 0x0001A364 // The start of a file that the muxer writes.
)

// These tables list the codes of the codecs for files with the lowest or the highest byte first.
var (
	littleTags = avformat.ParseTags(`
pcm_alaw: 0x10001
pcm_f32le: 0x4
pcm_f64le: 0x8
pcm_mulaw: 0x20001
pcm_s16le: 0x2
pcm_s24le: 0x3
pcm_s32le: 0x40004
pcm_s8: 0x1
`)
	bigTags = avformat.ParseTags(`
pcm_alaw: 0x10001
pcm_f32be: 0x4
pcm_f64be: 0x8
pcm_mulaw: 0x20001
pcm_s16be: 0x2
pcm_s24be: 0x3
pcm_s32be: 0x40004
pcm_s8: 0x1
`)
)

func init() {
	d := avformat.Descriptor{Name: "ircam", LongName: "Berkeley/IRCAM/CARL Sound Format", Extensions: []string{"sf", "ircam"}}
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{Descriptor: d, GenericIndex: true, Probe: probe, Open: open})
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: d, AudioCodec: avcodec.PCMS16LE, Tags: avformat.TagTables{littleTags}, OneStreamPerType: true, New: newMuxer,
	})
}

// probe implements the function Probe of the descriptor.
//
// Parameters:
//   - start: the start of the file.
func probe(start []byte) int {
	if len(start) < 12 {
		return 0
	}
	isBig := start[0] == 0x64 && start[1] == 0xA3 && start[2] >= 1 && start[2] <= 4 && start[3] == 0
	isLittle := start[3] == 0x64 && start[2] == 0xA3 && start[1] >= 1 && start[1] <= 3 && start[0] == 0
	hasFormat := string(start[4:8]) != "\x00\x00\x00\x00" && string(start[8:12]) != "\x00\x00\x00\x00"
	if isBig || isLittle && hasFormat {
		return avformat.ProbeScoreMax / 4 * 3
	}
	return 0
}

// isLittle tells which byte of a number is first for each type of file. The key is the first number, lowest byte first.
var isLittle = map[uint32]bool{
	0x64A30100: false, 0x64A30200: true, 0x64A30300: false, 0x64A30400: true,
	magic: true, 0x0002A364: false, 0x0003A364: true,
}

// open implements the function Open of the descriptor.
//
// Parameters:
//   - in: the input.
func open(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	r := in.Reader
	little, known := isLittle[r.Uint32(binary.LittleEndian)]
	if !known {
		return nil, avutil.ErrInvalidData
	}
	order, tags := binary.ByteOrder(binary.BigEndian), bigTags
	if little {
		order, tags = binary.LittleEndian, littleTags
	}
	number, channels, tag := math.Float32frombits(r.Uint32(order)), r.Uint32(order), r.Uint32(order)
	rate := int(int32(int64(math.RoundToEven(float64(number)))))
	if channels == 0 || rate == 0 {
		return nil, avutil.ErrInvalidData
	}
	if channels > mostChannels {
		return nil, fmt.Errorf("%d channels: %w", channels, avutil.ErrUnsupported)
	}
	id := avformat.TagTables{tags}.Codec(tag)
	if id == avcodec.None {
		return nil, fmt.Errorf("unknown tag %x: %w", tag, avutil.ErrInvalidData)
	}
	s := in.AddStream(avcodec.Parameters{
		Type: avcodec.Audio, ID: id, SampleRate: rate, Layout: avutil.ChannelLayout{Channels: int(channels)},
		BitsPerCodedSample: id.BitsPerSample(), BlockAlign: id.BitsPerSample() * int(channels) / 8,
	}, avutil.Rational{Num: 1, Den: 90000})
	s.SetTimeBase(64, 1, int64(rate))
	r.Skip(headerSize - fieldsSize)
	return avformat.NewPCMDemuxer(in, s), nil
}

// muxer writes the header before the samples.
type muxer struct{ avformat.RawMuxer }

// newMuxer implements the function New of the descriptor.
//
// Parameters:
//   - out: the output.
func newMuxer(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
	return &muxer{avformat.RawMuxer{Out: out}}, nil
}

// WriteHeader implements [avformat.Muxer].
func (m *muxer) WriteHeader() error {
	w, s := m.Out.Writer, m.Out.Streams[0]
	tag, found := m.Out.Format.Tags.Tag(s.ID)
	if !found {
		return fmt.Errorf("the codec %s is not supported", s.ID)
	}
	for _, v := range []uint32{magic, math.Float32bits(float32(s.SampleRate)), uint32(s.Layout.Channels), tag} {
		w.Uint32(v)
	}
	w.Zeros(headerSize - fieldsSize)
	return nil
}
