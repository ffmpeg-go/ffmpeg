// Messages of RTMP connections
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

// Ported to Go from libavformat/rtmppkt.c and rtmppkt.h in FFmpeg 9.1.

// Package rtmp has the protocols rtmp, rtmps, rtmpt, rtmpts, rtmpe and rtmpte, which send and receive live streams. The data that
// they read and write is an FLV file.
//
// An RTMP connection has messages: audio, video, metadata and commands. The sender divides them into chunks, so that a large
// video frame does not delay the other messages. A chunk belongs to a channel, and its header has only the values that are
// different from those of the last message in the channel.
package rtmp

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"slices"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the types of messages.
const (
	kindChunkSize   = 1
	kindAbort       = 2
	kindBytesRead   = 3
	kindUserControl = 4
	kindWindow      = 5 // How many bytes a peer can receive without a report.
	kindBandwidth   = 6 // The same for the other direction.
	kindAudio       = 8
	kindVideo       = 9
	kindNotify      = 18 // The metadata.
	kindCommand     = 20
	kindTags        = 22 // A message that contains several FLV tags.
)

// These are the channels that the program uses.
const (
	channelNetwork = 2
	channelSystem  = 3
	channelAudio   = 4
	channelVideo   = 6
	channelSource  = 8
)

// These are the forms of the header of a chunk.
const (
	headerFull    = iota
	headerSame    // The stream is the same.
	headerDelta   // The size and the type are also the same.
	headerNothing // The difference of the times is also the same, or the chunk continues a message.
)

// longTime shows that the header has a time with 32 bits at its end.
const longTime = 0xFFFFFF

// message is a message of a connection.
type message struct {
	channel int
	kind    byte
	time    uint32 // In milliseconds.
	stream  uint32
	data    []byte
}

// header is the last header in a channel.
type header struct {
	kind   byte
	size   int
	time   uint32
	field  uint32 // The time or the difference in the header, with a maximum of longTime.
	stream uint32
}

// chunkWriter sends messages.
type chunkWriter struct {
	next   io.Writer
	size   int             // The largest number of bytes in a chunk.
	last   map[int]*header // The last message in each channel.
	buffer []byte
}

// newChunkWriter makes a writer.
//
// Parameters:
//   - next: the connection.
func newChunkWriter(next io.Writer) *chunkWriter {
	return &chunkWriter{next: next, size: firstChunkSize, last: map[int]*header{}}
}

// firstChunkSize is the size of the chunks at the start of a connection.
const firstChunkSize = 128

// forget makes sure that the next message in a channel has a full header.
//
// Parameters:
//   - channel: the channel.
func (w *chunkWriter) forget(channel int) { delete(w.last, channel) }

// write sends a message with one write operation.
//
// Parameters:
//   - m: the message.
func (w *chunkWriter) write(m *message) error {
	now := header{m.kind, len(m.data), m.time, 0, m.stream}
	form, field := headerFull, m.time
	if last := w.last[m.channel]; last != nil && last.stream == m.stream && m.time >= last.time {
		field -= last.time
		now.field = min(field, longTime)
		switch {
		case last.kind != now.kind || last.size != now.size:
			form = headerSame
		case last.field != now.field:
			form = headerDelta
		default:
			form = headerNothing
		}
	}
	now.field = min(field, longTime)
	w.last[m.channel] = &now

	b := binary.BigEndian
	out := append(w.buffer[:0], byte(form<<6|m.channel))
	if form != headerNothing {
		out = append(out, byte(now.field>>16), byte(now.field>>8), byte(now.field))
	}
	if form <= headerSame {
		out = append(out, byte(now.size>>16), byte(now.size>>8), byte(now.size), m.kind)
	}
	if form == headerFull {
		out = binary.LittleEndian.AppendUint32(out, m.stream)
	}
	for data := m.data; ; {
		if now.field == longTime {
			out = b.AppendUint32(out, field)
		}
		n := min(len(data), w.size)
		out = append(out, data[:n]...)
		if data = data[n:]; len(data) == 0 {
			break
		}
		out = append(out, byte(headerNothing<<6|m.channel))
	}
	w.buffer = out
	_, err := w.next.Write(out)
	return err
}

// incoming is a channel of a [chunkReader].
type incoming struct {
	header
	data []byte // The part of the message that is complete, or nil between two messages.
}

// chunkReader receives messages.
type chunkReader struct {
	next     *bufio.Reader
	size     int
	channels map[int]*incoming
	count    int64 // The number of bytes that the program read.
	memory   [4]byte
}

// newChunkReader makes a reader.
//
// Parameters:
//   - next: the connection.
func newChunkReader(next io.Reader) *chunkReader {
	return &chunkReader{next: bufio.NewReaderSize(next, 32<<10), size: firstChunkSize, channels: map[int]*incoming{}}
}

// firstMemory is the largest memory for a message at its start. The memory of a larger message grows with the data, so that a
// peer cannot use much memory without sending data.
const firstMemory = 64 << 10

// fill reads bytes. The end of the connection is an error here.
//
// Parameters:
//   - p: the memory for the bytes.
func (r *chunkReader) fill(p []byte) error {
	n, err := io.ReadFull(r.next, p)
	r.count += int64(n)
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return err
}

// number reads a big-endian number.
//
// Parameters:
//   - size: the number of bytes, with a maximum of 4.
func (r *chunkReader) number(size int) (v uint32, err error) {
	err = r.fill(r.memory[:size])
	for _, b := range r.memory[:size] {
		v = v<<8 | uint32(b)
	}
	return v, err
}

// read receives the next complete message. The error is io.EOF only if the connection ends between two messages.
func (r *chunkReader) read() (*message, error) {
	for {
		first, err := r.next.ReadByte()
		if err != nil {
			if err == io.EOF && r.isInMessage() {
				err = io.ErrUnexpectedEOF
			}
			return nil, err
		}
		r.count++
		if m, err := r.readChunk(first); m != nil || err != nil {
			return m, err
		}
	}
}

// isInMessage tells if a message is not complete.
func (r *chunkReader) isInMessage() bool {
	for _, c := range r.channels {
		if c.data != nil {
			return true
		}
	}
	return false
}

// abort removes the message in a channel that is not complete.
//
// Parameters:
//   - channel: the channel.
func (r *chunkReader) abort(channel int) {
	if c := r.channels[channel]; c != nil {
		c.data = nil
	}
}

// readChunk reads one chunk. The result is nil if the message is not complete.
//
// Parameters:
//   - first: the first byte of the chunk.
func (r *chunkReader) readChunk(first byte) (*message, error) {
	form, channel := first>>6, int(first&0x3F)
	if channel < 2 { // The number of the channel is in the next bytes.
		extra := r.memory[:channel+1]
		if err := r.fill(extra); err != nil {
			return nil, err
		}
		number := 64 + int(extra[0])
		if channel == 1 {
			number += int(extra[1]) << 8
		}
		channel = number
	}
	c := r.channels[channel]
	if c == nil {
		c = &incoming{}
		r.channels[channel] = c
	}
	now, err := r.readHeader(form, c)
	if err != nil {
		return nil, err
	}
	if c.data == nil {
		c.data = make([]byte, 0, min(now.size, firstMemory))
	} else if now.size != c.header.size {
		return nil, fmt.Errorf("the size of an RTMP message changed from %d to %d: %w", c.header.size, now.size, avutil.ErrInvalidData)
	} else {
		now.time, now.field = c.time, c.field // The chunk continues the message.
	}
	c.header = now
	start := len(c.data)
	end := start + min(now.size-start, r.size)
	c.data = slices.Grow(c.data, end-start)[:end]
	if err := r.fill(c.data[start:]); err != nil {
		return nil, err
	}
	if len(c.data) < now.size {
		return nil, nil
	}
	m := &message{channel, now.kind, now.time, now.stream, c.data}
	c.data = nil
	return m, nil
}

// readHeader reads the header of a chunk after the number of the channel.
//
// Parameters:
//   - form: the form of the header.
//   - c: the channel. The function does not change it.
func (r *chunkReader) readHeader(form byte, c *incoming) (h header, err error) {
	h = c.header
	if form != headerNothing {
		if h.field, err = r.number(3); err != nil {
			return h, err
		}
	}
	if form <= headerSame {
		size, err := r.number(3)
		if err != nil {
			return h, err
		}
		kind, err := r.number(1)
		if err != nil {
			return h, err
		}
		h.size, h.kind = int(size), byte(kind)
	}
	if form == headerFull {
		if err := r.fill(r.memory[:4]); err != nil {
			return h, err
		}
		h.stream = binary.LittleEndian.Uint32(r.memory[:4])
	}
	time := h.field
	if time == longTime {
		if time, err = r.number(4); err != nil {
			return h, err
		}
	}
	if form != headerFull {
		time += c.time
	}
	h.time = time
	return h, nil
}
