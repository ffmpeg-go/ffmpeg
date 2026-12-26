// The muxer for APNG files
// Copyright (c) 2015 Donny Yang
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

// Ported to Go from libavformat/apngenc.c in FFmpeg 9.1.

package apng

import (
	"fmt"
	"hash/crc32"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// muxer writes a frame when it knows the time of the next one, because a frame contains its duration.
type muxer struct {
	avformat.RawMuxer
	plays      uint32
	lastDelay  avutil.Rational
	delay      avutil.Rational // The duration of the previous frame.
	previous   *avcodec.Packet
	extradata  []byte
	frames     uint32
	animation  int64 // The position of the chunk with the number of frames, or zero.
	rateWarned bool
}

// newMuxer implements the function New of the descriptor.
//
// Parameters:
//   - out: the output.
//   - options: the private options.
func newMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	m := &muxer{
		RawMuxer: avformat.RawMuxer{Out: out}, plays: uint32(options.Int("plays", 1, 0, math.MaxUint16)),
		lastDelay: avutil.Option(options, "final_delay", avutil.Rational{Num: 0, Den: 1}, parseDelay),
		extradata: out.Streams[0].Extradata,
	}
	if m.lastDelay.Num > math.MaxUint16 || m.lastDelay.Den > math.MaxUint16 {
		m.lastDelay, _ = avutil.Reduce(int64(m.lastDelay.Num), int64(m.lastDelay.Den), math.MaxUint16)
		out.Warn(fmt.Sprintf("Last frame delay is too precise. Reducing to %d/%d.", m.lastDelay.Num, m.lastDelay.Den))
	}
	return m, nil
}

// parseDelay reads the option for the duration of the last frame.
//
// Parameters:
//   - s: the text.
func parseDelay(s string) (avutil.Rational, error) {
	r, err := avutil.ParseRational(s)
	if err == nil && (r.Num < 0 || r.Den <= 0 || r.Num/r.Den > math.MaxUint16) {
		err = fmt.Errorf("%q is not between 0 and %d", s, math.MaxUint16)
	}
	return r, err
}

// WriteHeader implements [avformat.Muxer]. The encoder gives the other headers.
func (m *muxer) WriteHeader() error {
	m.Out.Writer.WriteString(signature)
	return nil
}

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	if m.previous != nil {
		if err := m.writePrevious(p); err != nil {
			return err
		}
	}
	m.previous = p.Share()
	return nil
}

// WriteTrailer implements [avformat.Muxer].
func (m *muxer) WriteTrailer() error {
	if m.previous != nil {
		if err := m.writePrevious(nil); err != nil {
			return err
		}
	}
	w := m.Out.Writer
	m.writeChunk(chunkEnd, nil)
	if m.animation != 0 && w.Seekable() {
		w.SeekTo(m.animation)
		m.writeAnimation(m.frames)
	}
	return nil
}

// writeChunk writes a chunk with its size and its checksum.
//
// Parameters:
//   - name: the name of the chunk.
//   - contents: the contents.
func (m *muxer) writeChunk(name string, contents []byte) {
	w := m.Out.Writer
	w.Big32(uint32(len(contents)))
	w.WriteString(name)
	w.Write(contents)
	w.Big32(crc32.Update(crc32.ChecksumIEEE([]byte(name)), crc32.IEEETable, contents))
}

// writeAnimation writes the chunk with the number of frames.
//
// Parameters:
//   - frames: the number of frames.
func (m *muxer) writeAnimation(frames uint32) {
	m.writeChunk(chunkAnimation, big.AppendUint32(big.AppendUint32(nil, frames), m.plays))
}

// cutChunk divides data at the first chunk with a name.
//
// Parameters:
//   - data: some chunks.
//   - name: the name of the chunk.
//
// The results are the data before the chunk, the chunk, and the data after it. If there is no such chunk, all data is in the
// first result.
func cutChunk(data []byte, name string) (before, chunk, after []byte) {
	for at := 0; at+chunkSize <= len(data); {
		size := int(big.Uint32(data[at:])) + chunkSize
		if size > len(data)-at {
			break
		}
		if string(data[at+4:at+8]) == name {
			return data[:at], data[at : at+size], data[at+size:]
		}
		at += size
	}
	return data, nil, nil
}

// writePrevious writes the previous frame.
//
// Parameters:
//   - next: the next frame, or nil after the last one.
func (m *muxer) writePrevious(next *avcodec.Packet) error {
	w, p := m.Out.Writer, m.previous
	defer p.Release()
	if extradata := p.SideData.Get(avcodec.SideNewExtradata); len(extradata) > 0 {
		m.extradata = append([]byte(nil), extradata...)
	}
	if m.frames == 0 && next == nil {
		// One frame is a usual PNG picture, without the chunks for an animation.
		for _, part := range []struct {
			data []byte
			name string
		}{{m.extradata, chunkAnimation}, {p.Data, chunkFrame}} {
			before, _, after := cutChunk(part.data, part.name)
			w.Write(before)
			w.Write(after)
		}
		m.frames++
		return nil
	}
	if m.frames == 0 {
		w.Write(m.extradata)
		if _, animation, _ := cutChunk(m.extradata, chunkAnimation); animation == nil {
			m.animation = w.Tell()
			m.writeAnimation(math.MaxUint32) // The trailer writes the correct number.
		}
	}
	m.frames++
	before, frame, after := cutChunk(p.Data, chunkFrame)
	if frame == nil {
		w.Write(p.Data)
		return nil
	}
	if len(frame) != frameSize+chunkSize {
		return avutil.ErrInvalidData
	}
	contents := frame[8 : 8+frameSize]
	delay := avutil.Rational{Num: int(big.Uint16(contents[20:])), Den: int(big.Uint16(contents[22:]))}
	if delay.Num != 0 || delay.Den != 0 {
		m.delay = delay
		w.Write(p.Data)
		return nil
	}

	// The encoder does not know the duration.
	switch {
	case next != nil:
		base := m.Out.Streams[0].TimeBase
		var exact bool
		m.delay, exact = avutil.Reduce((next.DTS-p.DTS)*int64(base.Num), int64(base.Den), math.MaxUint16)
		if !exact && !m.rateWarned {
			m.Out.Warn("Frame rate is too high or specified too precisely. Unable to copy losslessly.")
			m.rateWarned = true
		}
	case m.lastDelay.Num > 0:
		m.delay = m.lastDelay
	}
	w.Write(before)
	changed := append([]byte(nil), contents...)
	big.PutUint16(changed[20:], uint16(m.delay.Num))
	big.PutUint16(changed[22:], uint16(m.delay.Den))
	m.writeChunk(chunkFrame, changed)
	w.Write(after)
	return nil
}
