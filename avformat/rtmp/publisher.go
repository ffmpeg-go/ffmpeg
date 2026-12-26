// Output of RTMP streams
// Copyright (c) 2009 Konstantin Shishkov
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

// Ported to Go from libavformat/rtmpproto.c in FFmpeg 9.1.

package rtmp

import (
	"errors"
	"fmt"
	"io"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/internal/amf"
)

// These are the errors for an operation in the incorrect direction.
var (
	errOnlyRead  = errors.New("the RTMP connection is only for input")
	errOnlyWrite = errors.New("the RTMP connection is only for output")
)

// publisher sends an FLV file as a stream.
type publisher struct {
	avformat.NotSeekable
	*session
	skip    int    // The number of bytes that are not a part of a tag.
	pending []byte // A tag that is not complete.

	received chan struct{} // It closes when the other program does not send more messages.
	err      error         // The reason. Read it only after the channel closed.
}

// These are the sizes of the parts of an FLV file that are not in the stream.
const (
	fileHeaderSize = 13
	tagEndSize     = 4
)

// newPublisher starts to send a stream. A goroutine receives the messages of the other program during this.
//
// Parameters:
//   - s: the connection.
func newPublisher(s *session) avformat.Resource {
	p := &publisher{session: s, skip: fileHeaderSize, received: make(chan struct{})}
	go func() {
		defer close(p.received)
		for p.err == nil {
			_, p.err = s.receive()
		}
	}()
	return p
}

// Write implements [avformat.Resource].
func (p *publisher) Write(data []byte) (int, error) {
	select {
	case <-p.received:
		if p.err == io.EOF {
			return 0, errors.New("the other program ended the RTMP stream")
		}
		return 0, fmt.Errorf("the RTMP stream ended: %w", p.err)
	default:
	}
	size := len(data)
	if len(p.pending) > 0 {
		p.pending = append(p.pending, data...)
		data = p.pending
	}
	for {
		skipped := min(p.skip, len(data))
		p.skip -= skipped
		data = data[skipped:]
		if len(data) < tagHeaderSize {
			break
		}
		end := tagHeaderSize + (int(data[1])<<16 | int(data[2])<<8 | int(data[3]))
		if len(data) < end {
			break
		}
		if err := p.sendTag(data[:end]); err != nil {
			return 0, err
		}
		data, p.skip = data[end:], tagEndSize
	}
	p.pending = append(p.pending[:0], data...)
	return size, nil
}

// sendTag sends one tag.
//
// Parameters:
//   - tag: the header and the contents.
func (p *publisher) sendTag(tag []byte) error {
	m := message{
		channel: channelAudio, kind: tag[0], stream: p.stream, data: tag[tagHeaderSize:],
		time: uint32(tag[7])<<24 | uint32(tag[4])<<16 | uint32(tag[5])<<8 | uint32(tag[6]),
	}
	if m.kind == kindVideo {
		m.channel = channelVideo
	}
	if m.kind == kindNotify && (startsWith(m.data, metadata) || startsWith(m.data, sampleAccess)) {
		var b amf.Buffer
		b.String(setFrame)
		m.data = append(b, m.data...)
	}
	p.guard.Lock()
	defer p.guard.Unlock()
	if m.kind == kindNotify || m.time == 0 {
		p.out.forget(m.channel) // Some servers need a full header here.
	}
	return p.out.write(&m)
}

// Read implements [avformat.Resource].
func (p *publisher) Read([]byte) (int, error) { return 0, errOnlyWrite }

// Close implements [avformat.Resource].
func (p *publisher) Close() error { return p.close(p.received) }
