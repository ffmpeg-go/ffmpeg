// The demuxer and the muxer for AEA files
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

// Ported to Go from libavformat/aeadec.c and libavformat/aeaenc.c in FFmpeg 9.1.

// Package aea reads and writes AEA files, which contain the ATRAC1 audio of a MiniDisc.
package aea

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

const (
	headerSize = 2048 // This number is also the first field of a file.
	titleSize  = 256
	unitSize   = 212 // The number of bytes for one channel.
	sampleRate = 44100
	codec      = avcodec.ID("atrac1")
)

func init() {
	d := avformat.Descriptor{Name: "aea", LongName: "MD STUDIO audio", Extensions: []string{"aea"}}
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{Descriptor: d, GenericIndex: true, Probe: probe, Open: open})
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: d, AudioCodec: codec, OnlyUsualCodecs: true, OneStreamPerType: true, New: newMuxer,
	})
}

// probe implements the function Probe of the descriptor. The two bytes at the start of a unit must be the same in both
// channels.
//
// Parameters:
//   - start: the start of the file.
func probe(start []byte) int {
	if len(start) <= headerSize+unitSize || binary.LittleEndian.Uint32(start) != headerSize {
		return 0
	}
	channels := int(start[titleSize+8])
	if channels != 1 && channels != 2 {
		return 0
	}
	score := avformat.ProbeScoreMax / 4
	for i := headerSize + channels*unitSize; i+channels*unitSize <= len(start); i += channels * unitSize {
		if i+unitSize+2 <= len(start) && string(start[i:i+2]) != string(start[i+unitSize:i+unitSize+2]) {
			return 0
		}
		score++
	}
	return min(score, avformat.ProbeScoreMax)
}

// demuxer reads one unit of each channel in a packet.
type demuxer struct{ *avformat.PCMDemuxer }

// open implements the function Open of the descriptor.
//
// Parameters:
//   - in: the input.
func open(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	r := in.Reader
	r.Skip(4)
	title, err := r.Bytes(titleSize)
	if err != nil {
		return nil, err
	}
	r.Skip(4) // The number of units.
	channels := int(r.Byte())
	r.Skip(headerSize - titleSize - 9)
	if channels < 1 || channels > 8 {
		return nil, fmt.Errorf("%d channels: %w", channels, avutil.ErrInvalidData)
	}
	s := in.AddStream(avcodec.Parameters{
		Type: avcodec.Audio, ID: codec, SampleRate: sampleRate, BitRate: 146000 * int64(channels),
		Layout: avutil.DefaultLayout(channels), BlockAlign: unitSize * channels,
	}, avutil.Rational{Num: 1, Den: sampleRate})
	if text, _, _ := strings.Cut(string(title), "\x00"); text != "" {
		s.Metadata.Set("title", text)
	}
	return &demuxer{avformat.NewPCMDemuxer(in, s)}, nil
}

// ReadPacket implements [avformat.Demuxer].
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	return d.In.Reader.ReadPacket(p, d.Stream.BlockAlign)
}

// muxer writes the units after a header.
type muxer struct {
	avformat.RawMuxer
	packets int64
}

// newMuxer implements the function New of the descriptor.
//
// Parameters:
//   - out: the output.
func newMuxer(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
	s := out.Streams[0]
	if s.Layout.Channels != 1 && s.Layout.Channels != 2 {
		return nil, fmt.Errorf("only maximum 2 channels are supported in the audio stream, %d channels were found", s.Layout.Channels)
	}
	if s.SampleRate != sampleRate {
		return nil, errors.New("invalid sample rate, AEA only supports 44.1kHz")
	}
	return &muxer{RawMuxer: avformat.RawMuxer{Out: out}}, nil
}

// WriteHeader implements [avformat.Muxer].
func (m *muxer) WriteHeader() error {
	w, s := m.Out.Writer, m.Out.Streams[0]
	w.Uint32(headerSize)
	title, _ := s.Metadata.Get("title")
	if len(title) > titleSize {
		m.Out.Warn("Title too long, truncated to 256 bytes.")
		title = title[:titleSize]
	}
	w.WriteString(title)
	w.Zeros(titleSize - len(title))
	w.Uint32(0) // The number of units.
	w.Byte(byte(s.Layout.Channels))
	w.Zeros(headerSize - titleSize - 9)
	return nil
}

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	m.packets++
	return m.RawMuxer.WritePacket(p)
}

// WriteTrailer implements [avformat.Muxer].
func (m *muxer) WriteTrailer() error {
	w := m.Out.Writer
	if !w.Seekable() {
		m.Out.Warn("Unable to rewrite AEA header.")
		return nil
	}
	end := w.Tell()
	w.SeekTo(titleSize + 4)
	w.Uint32(uint32(min(m.packets*int64(m.Out.Streams[0].Layout.Channels), math.MaxUint32)))
	w.SeekTo(end)
	return nil
}
