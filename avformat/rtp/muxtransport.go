// Muxer for an MPEG transport stream in RTP
// Copyright (c) 2011 Martin Storsjo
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

// Ported to Go from libavformat/rtpenc_mpegts.c in FFmpeg 9.1.

package rtp

import (
	"errors"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "rtp_mpegts", LongName: "RTP/mpegts output format", Options: avformat.OptionNames(new(transportOptions).read),
		},
		AudioCodec: avcodec.AAC, VideoCodec: avcodec.MPEG4, New: newTransportMuxer,
	})
}

// transportOptions has the options of the two muxers that work together.
type transportOptions struct{ stream, packets map[string]string }

// read reads the options.
//
// Parameters:
//   - o: the options.
func (t *transportOptions) read(o *avutil.Options) {
	t.stream, t.packets = o.Pairs("mpegts_muxer_options"), o.Pairs("rtp_muxer_options")
}

// transportMuxer makes a transport stream with all streams, and sends it as one RTP stream.
type transportMuxer struct {
	out    *avformat.Output
	stream *avformat.Output // It makes the transport stream.
	sender *avformat.Output // It sends the transport stream.
	last   int64            // The decoding time of the last packet in the time base of the sender.
}

// newTransportMuxer makes a muxer.
//
// Parameters: refer to [avformat.MuxerDescriptor].
func newTransportMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	var o transportOptions
	o.read(options)
	format, err := avformat.MuxerByName("mpegts")
	if err != nil {
		return nil, err
	}
	m := &transportMuxer{out: out, stream: out.Nested(format)}
	m.stream.Metadata.Merge(&out.Metadata)
	for _, s := range out.Streams {
		m.stream.Copy(s)
	}
	if o.stream == nil {
		o.stream = map[string]string{}
	}
	if err := out.StartNested(m.stream, o.stream); err != nil {
		return nil, err
	}
	for i, s := range out.Streams {
		inner := m.stream.Streams[i]
		s.SetTimeBase(33, int64(inner.TimeBase.Num), int64(inner.TimeBase.Den))
		s.TakeFilter(inner)
	}
	if format, err = avformat.MuxerByName("rtp"); err != nil {
		return nil, err
	}
	m.sender = out.Nested(format)
	m.sender.Writer = out.Writer
	m.sender.AddStream(avcodec.Parameters{Type: avcodec.Data, ID: "mpegts"}, avutil.Rational{Num: 1, Den: 90000})
	if o.packets == nil {
		o.packets = map[string]string{}
	}
	return m, out.StartNested(m.sender, o.packets)
}

// WriteHeader implements [avformat.Muxer].
func (m *transportMuxer) WriteHeader() error { return nil }

// WritePacket implements [avformat.Muxer].
func (m *transportMuxer) WritePacket(p *avcodec.Packet) error {
	pts, dts, base := p.PTS, p.DTS, m.out.Streams[p.Stream].TimeBase
	if err := m.stream.WritePacket(p); err != nil {
		return err
	}
	return m.send(pts, dts, base)
}

// send sends the data that the first muxer made.
//
// Parameters:
//   - pts, dts: the times of the data.
//   - base: their time base.
func (m *transportMuxer) send(pts, dts int64, base avutil.Rational) error {
	if err := m.stream.Writer.Flush(); err != nil {
		return err
	}
	data := m.stream.Writer.Contents()
	if len(data) == 0 {
		return nil
	}
	p := &avcodec.Packet{PTS: pts, DTS: dts}
	p.Data = append(p.Data, data...)
	m.stream.Writer.Reset()
	p.Rescale(base, m.sender.Streams[0].TimeBase)
	m.last = p.DTS
	return m.sender.WritePacket(p)
}

// WriteTrailer implements [avformat.Muxer].
func (m *transportMuxer) WriteTrailer() error {
	err := m.stream.Muxer().WriteTrailer()
	if err == nil {
		// The transport stream keeps the last audio packets until its end. FFmpeg does not send them.
		err = m.send(m.last, m.last, m.sender.Streams[0].TimeBase)
	}
	return errors.Join(err, m.sender.Muxer().WriteTrailer())
}
