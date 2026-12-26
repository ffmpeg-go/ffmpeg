// The muxer for WebP files
// Copyright (c) 2014 Michael Niedermayer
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

// Ported to Go from libavformat/webpenc.c in FFmpeg 9.1.

package webp

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// muxer writes a frame when it knows the time of the next one, because a frame contains its duration.
type muxer struct {
	avformat.RawMuxer
	plays      int
	previous   *avcodec.Packet
	frames     int
	hasHeader  bool
	isComplete bool // The encoder made the full file with its animation.
}

// newMuxer implements the function New of the descriptor.
//
// Parameters:
//   - out: the output.
//   - options: the private options.
func newMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	out.Streams[0].SetTimeBase(24, 1, 1000)
	return &muxer{RawMuxer: avformat.RawMuxer{Out: out}, plays: options.Int("loop", 1, 0, math.MaxUint16)}, nil
}

// skipFile returns the size of the header RIFF at the start of a picture.
//
// Parameters:
//   - data: the picture.
func skipFile(data []byte) int {
	if len(data) >= 12 && string(data[:4]) == chunkFile {
		return 12
	}
	return 0
}

// isAnimation tells if a packet contains a full animation.
//
// Parameters:
//   - data: the packet.
func isAnimation(data []byte) (bool, error) {
	start := skipFile(data)
	if len(data) < start+4 {
		return false, avutil.ErrInvalidData
	}
	if string(data[start:start+4]) != chunkHeader {
		return false, nil
	}
	if len(data) < start+9 {
		return false, avutil.ErrInvalidData
	}
	return data[start+8]&flagAnimation != 0, nil
}

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	if len(p.Data) == 0 {
		return nil
	}
	animation, err := isAnimation(p.Data)
	if err != nil {
		return err
	}
	if m.isComplete = m.isComplete || animation; m.isComplete {
		m.Out.Writer.Write(p.Data)
		m.hasHeader = true
	} else {
		if _, err := m.writePrevious(false, p.PTS); err != nil {
			return err
		}
		m.previous = p.Share()
	}
	m.frames++
	return nil
}

// WriteTrailer implements [avformat.Muxer].
func (m *muxer) WriteTrailer() error {
	w := m.Out.Writer
	if m.isComplete {
		const playsPosition = 42
		if m.plays != 0 && w.Seekable() {
			w.SeekTo(playsPosition)
			w.Uint16(uint16(m.plays))
		}
		return nil
	}
	hasSize, err := m.writePrevious(true, avutil.NoTimestamp)
	if err != nil || hasSize {
		return err
	}
	if size := w.Tell(); size >= 8 && w.Seekable() {
		w.SeekTo(4)
		w.Uint32(uint32(size - 8))
		w.SeekTo(size)
	}
	return nil
}

// writePrevious writes the previous frame.
//
// Parameters:
//   - isLast: true if there are no more frames.
//   - next: the time of the next frame, or [avutil.NoTimestamp].
//
// The result is true if the function wrote the header of the file with the correct size.
func (m *muxer) writePrevious(isLast bool, next int64) (hasSize bool, err error) {
	p := m.previous
	if p == nil {
		return false, nil
	}
	data := p.Data
	start, flags := skipFile(data), byte(0)
	hasFlags := len(data) > start+8 && string(data[start:start+4]) == chunkHeader
	if hasFlags {
		end := int64(start) + 8 + int64(little.Uint32(data[start+4:]))
		if end > int64(len(data)) {
			return false, avutil.ErrInvalidData
		}
		flags, start = data[start+8], int(end)
	}
	data = data[start:]

	var b []byte
	stream := m.Out.Streams[0]
	// size adds the size of the picture to the header.
	size := func() {
		b = append24(b, stream.Width-1)
		b = append24(b, stream.Height-1)
	}
	if hasSize = !m.hasHeader; hasSize {
		b = append(b, chunkFile+"\x00\x00\x00\x00"+formWebP...)
		m.hasHeader = true
		m.frames = min(m.frames, 1)
	}
	if m.frames == 1 {
		if !isLast {
			hasFlags = true
			flags |= flagAnimation | flagAlpha
		}
		if hasFlags {
			b = little.AppendUint32(append(b, chunkHeader...), headerSize)
			b = append(b, flags, 0, 0, 0)
			size()
		}
		if !isLast {
			b = little.AppendUint32(append(b, chunkAnimation...), 6)
			b = append(b, 0xFF, 0xFF, 0xFF, 0xFF) // The color of the background.
			b = little.AppendUint16(b, uint16(m.plays))
		}
	}
	if !isLast && m.frames > 0 || m.frames > 1 {
		duration := p.Duration
		if p.PTS != avutil.NoTimestamp && next != avutil.NoTimestamp {
			duration = next - p.PTS
		}
		b = little.AppendUint32(append(b, chunkFrame...), uint32(frameHeaderSize+len(data)))
		b = append(b, 0, 0, 0, 0, 0, 0) // The position in the picture.
		size()
		b = append(append24(b, int(duration)), 0)
	}
	if hasSize = hasSize && isLast; hasSize {
		little.PutUint32(b[4:], uint32(len(b)-8+len(data)))
	}
	m.Out.Writer.Write(b)
	m.Out.Writer.Write(data)
	p.Release()
	m.previous = nil
	return hasSize, nil
}

// append24 adds a number with 3 bytes.
//
// Parameters:
//   - b: the bytes before the number.
//   - v: the number.
func append24(b []byte, v int) []byte { return append(b, byte(v), byte(v>>8), byte(v>>16)) }
