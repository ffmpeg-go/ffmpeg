// Muxers for streams without a container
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

// Ported to Go from libavformat/rawenc.c in FFmpeg 9.1.

package elementary

import (
	"errors"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	for _, d := range []struct {
		name, description string
		extensions        []string
		codec             avcodec.ID
		filter            packetFilter
	}{
		{name: "avs2", description: "raw AVS2-P2/IEEE1857.4 video", extensions: []string{"avs", "avs2"}, codec: "avs2"},
		{name: "avs3", description: "AVS3-P2/IEEE1857.10", extensions: []string{"avs3"}, codec: "avs3"},
		{
			name: "cavsvideo", description: "raw Chinese AVS (Audio Video Standard) video", extensions: []string{"cavs"},
			codec: "cavs",
		},
		{name: "dirac", description: "raw Dirac", extensions: []string{"drc", "vc2"}, codec: "dirac"},
		{name: "dnxhd", description: "raw DNxHD (SMPTE VC-3)", extensions: []string{"dnxhd", "dnxhr"}, codec: "dnxhd"},
		{name: "evc", description: "raw EVC video", extensions: []string{"evc"}, codec: avcodec.EVC},
		{name: "h261", description: "raw H.261", extensions: []string{"h261"}, codec: avcodec.H261},
		{name: "h263", description: "raw H.263", extensions: []string{"h263"}, codec: avcodec.H263},
		{
			name: "h264", description: "raw H.264 video", extensions: []string{"h264", "264"}, codec: avcodec.H264,
			filter: packetFilter{name: "h264_mp4toannexb", ifSized: true},
		},
		{
			name: "hevc", description: "raw HEVC video", extensions: []string{"hevc", "h265", "265"}, codec: avcodec.HEVC,
			filter: packetFilter{name: "hevc_mp4toannexb", ifSized: true},
		},
		{name: "m4v", description: "raw MPEG-4 video", extensions: []string{"m4v"}, codec: avcodec.MPEG4},
		{
			name: "mjpeg", description: "raw MJPEG video", extensions: []string{"mjpg", "mjpeg"},
			codec: avcodec.MJPEG,
		},
		{
			name: "mpeg1video", description: "raw MPEG-1 video", extensions: []string{"mpg", "mpeg", "m1v"},
			codec: avcodec.MPEG1Video,
		},
		{name: "mpeg2video", description: "raw MPEG-2 video", extensions: []string{"m2v"}, codec: avcodec.MPEG2Video},
		{
			name: "obu", description: "AV1 low overhead OBU", extensions: []string{"obu"}, codec: avcodec.AV1,
			filter: packetFilter{name: "av1_metadata", options: map[string]string{"td": "insert"}},
		},
		{name: "vc1", description: "raw VC-1 video", extensions: []string{"vc1"}, codec: avcodec.VC1},
		{
			name: "vvc", description: "raw H.266/VVC video", extensions: []string{"vvc", "h266", "266"}, codec: avcodec.VVC,
			filter: packetFilter{name: "vvc_mp4toannexb", ifSized: true},
		},
	} {
		create := avformat.NewRawMuxer
		if d.filter.name != "" {
			create = func(out *avformat.Output, _ *avutil.Options) (avformat.Muxer, error) {
				return &filterMuxer{avformat.RawMuxer{Out: out}, d.filter}, nil
			}
		}
		avformat.RegisterMuxer(&avformat.MuxerDescriptor{
			Descriptor: avformat.Descriptor{Name: d.name, LongName: d.description, Extensions: d.extensions},
			VideoCodec: d.codec, OnlyUsualCodecs: true, OneStreamPerType: true, NoTimestamps: true, New: create,
		})
	}
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "data", LongName: "raw data"}, NoTimestamps: true, New: newData,
	})
}

// packetFilter is the bitstream filter that changes the packets of a codec to the form for a stream without a container.
type packetFilter struct {
	name    string
	options map[string]string
	ifSized bool // The filter is only necessary if the packets have no start codes.
}

// filterMuxer is a muxer that puts a filter before the stream if it is necessary.
type filterMuxer struct {
	avformat.RawMuxer
	filter packetFilter
}

// CheckStream implements [avformat.StreamChecker].
func (m *filterMuxer) CheckStream(s *avformat.Stream, p *avcodec.Packet) (bool, error) {
	const smallest = 5 // A smaller packet does not contain a unit.
	if m.filter.ifSized && (len(p.Data) < smallest || nal.HasStartCode(p.Data)) {
		return true, nil
	}
	return true, m.Out.AddFilter(s, m.filter.name, m.filter.options)
}

// newData makes a muxer that writes the packets of one stream of any type.
//
// Parameters:
//   - out: the output.
//   - options: the private options.
func newData(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	if len(out.Streams) != 1 {
		return nil, errors.New("this muxer supports only one stream")
	}
	return avformat.NewRawMuxer(out, options)
}
