// Sessions with one connection for all streams
// Copyright (c) 2026 The ffmpeg-go authors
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

package rtsp

import (
	"io"
	"time"

	"github.com/avsuite-go/ffmpeg/avformat"
)

// Carrier is one connection for all streams of a session. A different protocol, such as WebRTC, supplies it.
type Carrier interface {
	// Next waits for a packet of RTP or RTCP. The result stream is the index of the stream in the description.
	//
	// Parameters:
	//   - expired: stops the wait with the error [os.ErrDeadlineExceeded]. It can be nil.
	Next(expired <-chan time.Time) (stream int, packet []byte, err error)

	// Write sends a report about the packets.
	io.Writer

	// Close stops the connection.
	io.Closer
}

// adapter makes a [carrier] from a [Carrier].
type adapter struct {
	Carrier
	tracks []*track
}

// next implements [carrier].
func (a *adapter) next(expired <-chan time.Time) (delivery, error) {
	stream, packet, err := a.Next(expired)
	if err != nil {
		return delivery{}, err
	}
	return delivery{track: a.tracks[stream], data: packet}, nil
}

// close implements [carrier].
func (a *adapter) close() error { return a.Close() }

// NewSession receives the streams of a session from a connection of a different protocol.
//
// Parameters:
//   - in: the input.
//   - text: the description of the session in the format SDP.
//   - c: the connection. The demuxer closes it.
//   - queueSize: the largest number of packets that wait for a packet with a lower number, or -1 for the usual number.
func NewSession(in *avformat.Input, text string, c Carrier, queueSize int) (avformat.Demuxer, error) {
	s := &session{in: in}
	s.describe(parseDescription(text, "", accept, in.StreamLimit()))
	o := sessionOptions{queueSize: queueSize}
	if err := s.addReceivers(o.queueLength(in, false)); err != nil {
		return nil, err
	}
	for _, t := range s.tracks {
		t.reports = c
	}
	s.carrier = &adapter{c, s.tracks}
	return s, nil
}
