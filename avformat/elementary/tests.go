// Muxers for VC-1 test files and for video of the Commodore 64
// Copyright (c) 2008 Konstantin Shishkov
// Copyright (c) 2009 Tobias Bindhammer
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

// Ported to Go from libavformat/vc1testenc.c and libavformat/a64.c in FFmpeg 9.1.

package elementary

import (
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "vc1test", LongName: "VC-1 test bitstream", Extensions: []string{"rcv"}},
		VideoCodec: "wmv3", OneStreamPerType: true, OnlyUsualCodecs: true, New: newVC1TestMuxer,
	})
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "a64", LongName: "a64 - video for Commodore 64", Extensions: []string{"a64"}},
		VideoCodec: "a64_multi", OneStreamPerType: true, New: newCommodoreMuxer,
	})
}

// vc1TestMuxer writes WMV 9 video with a short header, and with a size and a time before each packet.
type vc1TestMuxer struct {
	avformat.RawMuxer
	frames uint32
}

// newVC1TestMuxer selects milliseconds for the times.
//
// Parameters:
//   - out: the output.
//   - options: the private options. There are none.
func newVC1TestMuxer(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
	out.Streams[0].SetTimeBase(32, 1, 1000)
	return &vc1TestMuxer{RawMuxer: avformat.RawMuxer{Out: out}}, nil
}

// WriteHeader implements [avformat.Muxer].
func (m *vc1TestMuxer) WriteHeader() error {
	const (
		mark          = 0xC5000000 // The other bits are the number of the pictures.
		sequenceSize  = 4
		parameterSize = 12
		constantRate  = 0x80000000 // The other bits are the size of the buffer of the decoder.
		variableRate  = 0xFFFFFFFF
	)
	w, s := m.Out.Writer, m.Out.Streams[0]
	w.Uint32(mark)
	w.Uint32(sequenceSize)
	sequence := [sequenceSize]byte{}
	copy(sequence[:], s.Extradata)
	w.Write(sequence[:])
	w.Uint32(uint32(s.Height))
	w.Uint32(uint32(s.Width))
	w.Uint32(parameterSize)
	w.Uint32(constantRate)
	w.Uint32(0) // The bit rate for the buffer.
	if rate := s.AverageRate; rate.Num == 1 && rate.Den != 0 {
		w.Uint32(uint32(rate.Den))
	} else {
		w.Uint32(variableRate)
	}
	return nil
}

// WritePacket implements [avformat.Muxer].
func (m *vc1TestMuxer) WritePacket(p *avcodec.Packet) error {
	const keyFrame = 1 << 31
	if len(p.Data) == 0 {
		return nil
	}
	size := uint32(len(p.Data))
	if p.Key {
		size |= keyFrame
	}
	m.Out.Writer.Uint32(size)
	m.Out.Writer.Uint32(uint32(p.PTS))
	m.frames++
	return m.RawMuxer.WritePacket(p)
}

// WriteTrailer implements [avformat.Muxer]. It writes the number of the pictures into the header.
func (m *vc1TestMuxer) WriteTrailer() error {
	if w := m.Out.Writer; w.Seekable() {
		w.SeekTo(0)
		w.Uint16(uint16(m.frames))
		w.Byte(byte(m.frames >> 16))
	}
	return nil
}

// commodoreMuxer writes video that a program on a Commodore 64 can load.
type commodoreMuxer struct{ avformat.RawMuxer }

// newCommodoreMuxer examines the codec.
//
// Parameters:
//   - out: the output.
//   - options: the private options. There are none.
func newCommodoreMuxer(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
	const fewest = 4 // The extradata has the number of pictures for each set of characters.
	s := out.Streams[0]
	if len(s.Extradata) < fewest {
		return nil, fmt.Errorf("missing extradata: %w", avutil.ErrInvalidData)
	}
	if s.ID != "a64_multi" && s.ID != "a64_multi5" {
		return nil, fmt.Errorf("the format cannot have the codec %s: %w", s.ID, avutil.ErrInvalidData)
	}
	return &commodoreMuxer{avformat.RawMuxer{Out: out}}, nil
}

// WriteHeader implements [avformat.Muxer].
func (m *commodoreMuxer) WriteHeader() error {
	const loadAddress = 0x4000
	m.Out.Writer.Uint16(loadAddress)
	return nil
}
