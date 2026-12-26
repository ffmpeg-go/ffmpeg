// Playback of RTMP streams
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
	"encoding/binary"
	"io"
	"time"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/internal/amf"
)

// tagHeaderSize is the size of the header of an FLV tag.
const tagHeaderSize = 11

// player receives a stream, and gives it to the reader as an FLV file.
type player struct {
	avformat.NotSeekable
	*session
	buffer                          []byte // The data of the file that the reader did not read.
	next                            int    // The position in the buffer.
	hasAudio, hasVideo, hasMetadata bool
}

// newPlayer waits for the first data, because the header of the file tells which streams there are.
//
// Parameters:
//   - s: the connection.
func newPlayer(s *session) (avformat.Resource, error) {
	p := &player{session: s}
	for !p.hasAudio && !p.hasVideo && !p.hasMetadata {
		if err := p.fill(); err != nil {
			s.conn.Close()
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return nil, err
		}
	}
	const hasVideo, hasAudio = 1, 4
	flags := byte(0)
	if p.hasVideo {
		flags |= hasVideo
	}
	if p.hasAudio {
		flags |= hasAudio
	}
	file := []byte{'F', 'L', 'V', 1, flags, 0, 0, 0, 9, 0, 0, 0, 0}
	if !p.hasMetadata && s.duration > 0 {
		var b amf.Buffer
		b.String(metadata)
		b.MixedArray(1)
		b.Key("duration")
		b.Number(s.duration)
		b.End()
		file = appendTag(file, kindNotify, 0, b)
	}
	p.buffer = append(file, p.buffer...)
	return p, nil
}

// appendTag adds an FLV tag.
//
// Parameters:
//   - file: the data of the file.
//   - kind: the type of the tag.
//   - time: the time in milliseconds.
//   - data: the contents of the tag.
func appendTag(file []byte, kind byte, time uint32, data []byte) []byte {
	size := len(data)
	file = append(file, kind, byte(size>>16), byte(size>>8), byte(size),
		byte(time>>16), byte(time>>8), byte(time), byte(time>>24), 0, 0, 0)
	return binary.BigEndian.AppendUint32(append(file, data...), uint32(size+tagHeaderSize))
}

// fill receives messages until there is more data.
func (p *player) fill() error {
	p.buffer, p.next = append(p.buffer[:0], p.buffer[p.next:]...), 0
	for {
		m, err := p.receive()
		if err != nil {
			if err == io.EOF && p.state != stateStopped && !p.listen {
				err = io.ErrUnexpectedEOF // The server did not tell that the stream ends.
			}
			return err
		}
		if p.state != stateReady || len(m.data) == 0 {
			continue
		}
		switch m.kind {
		case kindAudio:
			p.hasAudio = true
		case kindVideo:
			p.hasVideo = true
		case kindNotify:
			m.data = p.examineNotification(m.data)
		case kindTags:
			p.addTags(m)
			return nil
		default:
			continue
		}
		p.buffer = appendTag(p.buffer, m.kind, m.time, m.data)
		return nil
	}
}

// examineNotification finds which streams there are. The result is the notification without the command for the server.
//
// Parameters:
//   - data: the notification.
func (p *player) examineNotification(data []byte) []byte {
	if startsWith(data, setFrame) {
		return data[3+len(setFrame):]
	}
	kind := 3 + len(metadata)
	if !startsWith(data, metadata) || len(data) <= kind || data[kind] != amf.MixedArray {
		return data
	}
	p.hasMetadata = true
	values, _ := amf.Parse(data)
	if len(values) > 1 {
		if members, ok := values[1].(amf.Members); ok {
			p.hasVideo = p.hasVideo || members.Get("videocodecid") != nil
			p.hasAudio = p.hasAudio || members.Get("audiocodecid") != nil
		}
	}
	return data
}

// addTags adds the tags of a message that contains several tags. The time of the message replaces the time of the first tag.
//
// Parameters:
//   - m: the message.
func (p *player) addTags(m *message) {
	time, last := m.time, uint32(0)
	for data := m.data; len(data) > tagHeaderSize; {
		size := int(data[1])<<16 | int(data[2])<<8 | int(data[3])
		now := uint32(data[7])<<24 | uint32(data[4])<<16 | uint32(data[5])<<8 | uint32(data[6])
		if last == 0 {
			last = now
		}
		time += now - last
		last = now
		end := tagHeaderSize + size
		if end+4 > len(data) {
			p.access.Warn("An RTMP message has an incomplete tag")
			return
		}
		p.buffer = appendTag(p.buffer, data[0], time, data[tagHeaderSize:end])
		data = data[end+4:]
	}
}

// Read implements [avformat.Resource].
func (p *player) Read(b []byte) (int, error) {
	for p.next == len(p.buffer) {
		if err := p.fill(); err != nil {
			return 0, err
		}
	}
	n := copy(b, p.buffer[p.next:])
	p.next += n
	return n, nil
}

// Write implements [avformat.Resource].
func (p *player) Write([]byte) (int, error) { return 0, errOnlyRead }

// SeekToTime implements [avformat.TimeSeeker].
func (p *player) SeekToTime(to time.Duration) error {
	var b amf.Buffer
	b.Values("seek", 0.0, nil, float64(to.Milliseconds()))
	if err := p.send(&message{channel: channelSystem, kind: kindCommand, stream: p.stream, data: b}); err != nil {
		return err
	}
	p.buffer, p.next, p.state = nil, 0, stateSeeking
	return nil
}

// Close implements [avformat.Resource].
func (p *player) Close() error {
	var received chan struct{}
	if p.state == stateStopped && outputOf(p.conn) != nil {
		// The other program can send more commands after the end of the stream. If the connection closes too early, that program gets an error.
		received = make(chan struct{})
		go func() {
			defer close(received)
			io.Copy(io.Discard, p.conn)
		}()
	}
	p.close(received) // The stream is complete, or the user stopped it. Thus an error is not important.
	return nil
}
