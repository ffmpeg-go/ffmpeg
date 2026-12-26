// Muxer that discards its input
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

// Ported to Go from libavformat/nullenc.c in FFmpeg 9.1.

// Package null contains the muxer that discards all packets. It is for tests and for the measurement of the speed.
package null

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "null", LongName: "raw null video"},
		AudioCodec: avcodec.PCMS16LE, VideoCodec: avcodec.WrappedFrame,
		NoFile: true, NoTimestamps: true, VariableRate: true, New: newMuxer,
	})
}

// muxer discards all packets.
type muxer struct{ avformat.RawMuxer }

// newMuxer makes the muxer.
//
// Parameters:
//   - out: the output.
func newMuxer(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
	return &muxer{avformat.RawMuxer{Out: out}}, nil
}

// WritePacket does nothing.
func (*muxer) WritePacket(*avcodec.Packet) error { return nil }
