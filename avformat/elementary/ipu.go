// Demuxer for IPU video
// Copyright (c) 2020 Paul B Mahol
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

// Ported to Go from libavformat/ipudec.c in FFmpeg 9.1.

package elementary

import (
	"encoding/binary"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avformat"
	"github.com/ffmpeg-go/ffmpeg/avformat/raw"
	"github.com/ffmpeg-go/ffmpeg/avutil"
)

// ipuSignature is at the start of each file with IPU video. After it come the size of the file (4 bytes), the width and the
// height (2 bytes each), and the number of pictures (4 bytes).
const (
	ipuSignature  = "ipum"
	ipuHeaderSize = 16
)

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "ipu", LongName: "raw IPU Video", Extensions: []string{"ipu"}, Options: raw.Options,
		},
		Probe: probeIPU, GenericIndex: true, Open: openIPU,
	})
}

// probeIPU is the Probe function for IPU video.
//
// Parameters:
//   - data: the start of the file.
func probeIPU(data []byte) int {
	order := binary.LittleEndian
	if len(data) < ipuHeaderSize || string(data[:4]) != ipuSignature ||
		order.Uint32(data[4:]) == 0 || order.Uint16(data[8:]) == 0 || order.Uint16(data[10:]) == 0 || order.Uint32(data[12:]) == 0 {
		return 0
	}
	return avformat.ProbeScoreMax
}

// openIPU reads the header of a file with IPU video.
//
// Parameters:
//   - in: the input.
//   - options: the private options.
func openIPU(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	r := in.Reader
	r.Skip(8)
	s := in.AddStream(avcodec.Parameters{Type: avcodec.Video, ID: avcodec.IPU}, avutil.Rational{Num: 1, Den: 25})
	s.Width, s.Height = int(r.Uint16(binary.LittleEndian)), int(r.Uint16(binary.LittleEndian))
	s.Frames = int64(r.Uint32(binary.LittleEndian))
	s.Start, s.Duration = 0, s.Frames
	return raw.New(in, s, options), options.Err()
}
