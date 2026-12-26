// RTP output inside a different output
// Copyright (c) 2010 Martin Storsjo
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

// Ported to Go from libavformat/rtpenc_chain.c in FFmpeg 9.1.

package rtp

import (
	"errors"
	"fmt"
	"maps"
	"strconv"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// NewSender makes an RTP output for one stream of a different output, for example of an RTSP output. The outer stream gets the time base that
// the RTP output needs.
//
// Parameters:
//   - out: the outer output.
//   - s: the stream of the outer output.
//   - resource: gets the packets. It must have a limit for the size of the packets.
//   - options: the options of the RTP muxer.
func NewSender(out *avformat.Output, s *avformat.Stream, resource avformat.Resource, options map[string]string) (*avformat.Output, error) {
	format, err := avformat.MuxerByName("rtp")
	if err != nil {
		return nil, err
	}
	inner := out.Nested(format)
	inner.Writer = avformat.NewWriter(resource)
	own := maps.Clone(options)
	if own == nil {
		own = map[string]string{}
	}
	if out.RealStart != 0 && out.RealStart != avutil.NoTimestamp {
		own["start_time_realtime"] = strconv.FormatInt(out.RealStart, 10)
	}
	copied := inner.Copy(s)
	if copied.Code < FirstDynamic {
		copied.Code = payloadNumber(&s.Parameters, own["rtpflags"] == "rfc2190", s.Index)
	}
	if err := out.StartNested(inner, own); err != nil {
		return nil, fmt.Errorf("stream %d: %w", s.Index, err)
	}
	s.SetTimeBase(32, int64(copied.TimeBase.Num), int64(copied.TimeBase.Den))
	s.TakeFilter(copied)
	return inner, nil
}

// PacketWriter is the resource for a sender of [NewSender]. It gives the packets to a function.
type PacketWriter struct {
	avformat.NotSeekable
	Limit int                       // The largest size of a packet.
	Send  func(packet []byte) error // It is nil until the connection is ready.
}

// Read implements [avformat.Resource].
func (*PacketWriter) Read([]byte) (int, error) { return 0, avutil.ErrUnsupported }

// Write implements [avformat.Resource].
func (w *PacketWriter) Write(packet []byte) (int, error) {
	if w.Send == nil {
		return 0, errors.New("the RTP connection is not ready")
	}
	if err := w.Send(packet); err != nil {
		return 0, err
	}
	return len(packet), nil
}

// MaxPacketSize implements [avformat.PacketResource].
func (w *PacketWriter) MaxPacketSize() int { return w.Limit }

// Close implements [avformat.Resource].
func (*PacketWriter) Close() error { return nil }

// Senders is the part of a muxer that has an RTP output for each stream.
type Senders []*avformat.Output

// WritePacket implements [avformat.Muxer].
func (s Senders) WritePacket(p *avcodec.Packet) error {
	sender := s[p.Stream]
	p.Stream = 0
	return sender.WritePacket(p)
}

// Close completes all streams.
func (s Senders) Close() error {
	var err error
	for _, out := range s {
		err = errors.Join(err, out.Close())
	}
	return err
}

// SetStartDate sets the date of the start if the user did not give it. All streams need the same date.
//
// Parameters:
//   - out: the output.
func SetStartDate(out *avformat.Output) {
	if out.RealStart == 0 || out.RealStart == avutil.NoTimestamp {
		out.RealStart = time.Now().UnixMicro()
	}
}
