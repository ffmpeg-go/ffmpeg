// The demuxers and the muxer for AMR files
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

// Ported to Go from libavformat/amr.c in FFmpeg 9.1.

// Package amr reads and writes AMR files, which contain narrow-band or wide-band speech from mobile telephones.
package amr

import (
	"encoding/binary"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/raw"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// codec is one of the two AMR codecs.
type codec struct {
	id        avcodec.ID
	tag       string
	rate      int
	signature string // The start of a file with one channel.
	channels  string // The start of a file with several channels. Their number follows.
	sizes     []int  // The size of a packet for each mode of the codec.
}

var (
	narrow = codec{"amr_nb", "samr", 8000, "#!AMR\n", "#!AMR_MC1.0\n", []int{13, 14, 16, 18, 20, 21, 27, 32, 6}}
	wide   = codec{"amr_wb", "sawb", 16000, "#!AMR-WB\n", "#!AMR-WB_MC1.0\n", []int{18, 24, 33, 37, 41, 47, 51, 59, 61, 6}}
)

func init() {
	d := avformat.Descriptor{Name: "amr", LongName: "3GPP AMR"}
	muxer := avformat.MuxerDescriptor{Descriptor: d, AudioCodec: narrow.id, OneStreamPerType: true, NoTimestamps: true, New: newMuxer}
	muxer.Extensions = []string{"amr"}
	avformat.RegisterMuxer(&muxer)
	d.Options = raw.Options
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{Descriptor: d, GenericIndex: true, Probe: probe, Open: open})
	registerRaw("amrnb", "raw AMR-NB", &narrow)
	registerRaw("amrwb", "raw AMR-WB", &wide)
}

// registerRaw adds the demuxer for files without a header.
//
// Parameters:
//   - name, longName: the name and the description of the format.
//   - c: the codec.
func registerRaw(name, longName string, c *codec) {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: name, LongName: longName, Options: raw.Options},
		GenericIndex: true, Probe: c.probe,
		Open: func(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
			return c.open(in, options, 0, avutil.Mono)
		},
	})
}

// open makes a demuxer for the packets of a codec.
//
// Parameters:
//   - in: the input.
//   - options: the private options.
//   - tag: the code of the codec.
//   - layout: the channels.
func (c *codec) open(in *avformat.Input, options *avutil.Options, tag uint32, layout avutil.ChannelLayout) (avformat.Demuxer, error) {
	s := in.AddStream(avcodec.Parameters{
		Type: avcodec.Audio, ID: c.id, Tag: tag, SampleRate: c.rate, Layout: layout,
	}, avutil.Rational{Num: 1, Den: c.rate})
	return raw.New(in, s, options), options.Err()
}

// probe examines the start of a file without a header. There must be many correct packets.
//
// Parameters:
//   - start: the start of the file.
func (c *codec) probe(start []byte) int {
	at := func(i int) byte {
		if i < len(start) {
			return start[i]
		}
		return 0
	}
	valid, invalid := 0, 0
	for i := 0; i < len(start); {
		first := start[i]
		mode := int(first >> 3 & 0xF)
		if mode >= len(c.sizes) || first&7 != 4 {
			valid = 0
			invalid++
			i++
			continue
		}
		// All bytes of a packet are equal only if the data is not AMR.
		left := c.sizes[mode] - 1
		for ; left >= 0; left-- {
			if i++; at(i) != first {
				break
			}
		}
		if left > 0 {
			valid++
			i += left
		}
	}
	if valid > 100 && valid>>4 > invalid {
		return avformat.ProbeScoreExtension/2 + 1
	}
	return 0
}

// probe implements the function Probe of the descriptor.
//
// Parameters:
//   - start: the start of the file.
func probe(start []byte) int {
	if len(start) >= 5 && string(start[:5]) == narrow.signature[:5] {
		return avformat.ProbeScoreMax
	}
	return 0
}

// open implements the function Open of the descriptor.
//
// Parameters:
//   - in: the input.
//   - options: the private options.
func open(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	r := in.Reader
	var start [19]byte
	copy(start[:], r.Peek(len(start)))
	for _, c := range []*codec{&narrow, &wide} {
		tag := avformat.MakeTag(c.tag)
		if string(start[:len(c.signature)]) == c.signature {
			r.Skip(int64(len(c.signature)))
			return c.open(in, options, tag, avutil.Mono)
		}
		if size := len(c.channels); string(start[:size]) == c.channels {
			r.Skip(int64(size) + 4)
			channels := int(int32(binary.LittleEndian.Uint32(start[size:])))
			if channels < 1 {
				break
			}
			return c.open(in, options, tag, avutil.ChannelLayout{Channels: channels})
		}
	}
	return nil, avutil.ErrInvalidData
}

// muxer writes the header of a file before the packets.
type muxer struct{ avformat.RawMuxer }

// newMuxer implements the function New of the descriptor.
//
// Parameters:
//   - out: the output.
func newMuxer(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
	if id := out.Streams[0].ID; id != narrow.id && id != wide.id {
		return nil, fmt.Errorf("the codec %s is not possible in an AMR file", id)
	}
	return &muxer{avformat.RawMuxer{Out: out}}, nil
}

// WriteHeader implements [avformat.Muxer].
func (m *muxer) WriteHeader() error {
	signature := narrow.signature
	if m.Out.Streams[0].ID == wide.id {
		signature = wide.signature
	}
	m.Out.Writer.WriteString(signature)
	return nil
}
