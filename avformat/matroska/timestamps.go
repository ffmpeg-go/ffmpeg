// Muxer for lists of times
// Copyright (c) 2009 David Conrad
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

// Ported to Go from libavformat/mkvtimestamp_v2.c in FFmpeg 9.1.

package matroska

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "mkvtimestamp_v2", LongName: "extract pts as timecode v2 format, as defined by mkvtoolnix"},
		VideoCodec: avcodec.RawVideo,
		New: func(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
			out.Streams[0].SetTimeBase(64, 1, 1000)
			return &timeList{avformat.RawMuxer{Out: out}}, nil
		},
	})
}

// timeList writes the time of each packet in milliseconds. The tools of MKVToolNix can read the file.
type timeList struct{ avformat.RawMuxer }

// WriteHeader implements [avformat.Muxer].
func (m *timeList) WriteHeader() error {
	m.Out.Writer.WriteString("# timecode format v2\n")
	return nil
}

// WritePacket implements [avformat.Muxer].
func (m *timeList) WritePacket(p *avcodec.Packet) error {
	if p.Stream != 0 {
		m.Out.Warn("More than one stream unsupported")
	}
	m.Out.Writer.Printf("%d\n", p.DTS)
	return nil
}
