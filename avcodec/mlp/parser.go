// MLP parser
// Copyright (c) 2007 Ian Caulfield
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

// Ported to Go from libavcodec/mlp_parser.c in FFmpeg 9.1.

package mlp

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "mlp", Codecs: []avcodec.ID{avcodec.MLP, avcodec.TrueHD}, New: func() avcodec.FrameParser { return new(parser) },
	})
}

// parser finds the access units of a stream.
type parser struct {
	avcodec.Combiner
	isSynchronized bool
	left           int // The number of bytes that remain in the access unit, or zero if the size is not known.
	substreams     int
}

// isSync tells if a word is the start of a major header.
//
// Parameters:
//   - word: the word.
func isSync(word uint32) bool { return word&^1 == syncWord|typeTrueHD }

// synchronize finds the first major header. It removes the data before the access unit.
//
// Parameters:
//   - data: the data.
func (s *parser) synchronize(data []byte) (used int) {
	const last = 7 // The position of the last byte of the word in an access unit.
	for i, b := range data {
		s.State = s.State<<8 | uint32(b)
		if isSync(s.State) && s.Buffered()+i >= last {
			s.isSynchronized, s.left = true, 0
			s.Combine(i-last, data)
			return i - last
		}
	}
	s.Combine(avcodec.NotFound, data)
	return len(data)
}

// Parse implements [avcodec.FrameParser].
func (s *parser) Parse(p *avcodec.Parser, stream *avcodec.Parameters, data []byte) (frame []byte, used int) {
	p.Key = avcodec.KeyNo
	if len(data) == 0 {
		return nil, 0
	}
	frame, used = data, len(data)
	if !p.Complete {
		if !s.isSynchronized {
			return nil, s.synchronize(data)
		}
		if s.left == 0 {
			start := s.Pending()
			known := len(start)
			if known+len(data) < 2 {
				s.Combine(avcodec.NotFound, data)
				return nil, len(data)
			}
			if known < 2 {
				start = append([]byte(nil), start...)
				start = append(start, data[:2-known]...)
			}
			s.left = int(binary.BigEndian.Uint16(start)&0xFFF) * 2
			if s.left == 0 {
				s.isSynchronized = false
				return nil, 1
			}
			s.left -= known
		}
		next := s.left
		if next > len(data) {
			next = avcodec.NotFound
		}
		var complete bool
		if frame, complete = s.Combine(next, data); !complete {
			s.left -= len(data)
			return nil, len(data)
		}
		s.left, used = 0, next
	}

	if len(frame) >= 8 && isSync(binary.BigEndian.Uint32(frame[4:])) {
		h, err := parseHeader(frame[4:])
		if err != nil {
			s.isSynchronized = false
			return nil, 1
		}
		s.describe(p, stream, h)
		return frame, used
	}
	// The headers of the substreams come after the first 4 bytes. A flag tells that a header has 4 bytes, not 2.
	size := 4
	for range s.substreams {
		if size < len(frame) && frame[size]&0x80 != 0 {
			size += 2
		}
		size += 2
	}
	if parity(frame[:min(size, len(frame))]) != 0xF {
		s.isSynchronized = false
		return nil, 1
	}
	return frame, used
}

// describe gives the stream the format from a major header.
//
// Parameters:
//   - p: the parser.
//   - stream: the format of the stream.
//   - h: the header.
func (s *parser) describe(p *avcodec.Parser, stream *avcodec.Parameters, h *header) {
	p.Key, p.Duration = avcodec.KeyYes, h.unitSize
	stream.BitsPerRawSample, stream.SampleFormat = h.sampleBits[0], sampleFormat(h)
	stream.SampleRate, stream.FrameSize = h.sampleRates[0], h.unitSize
	mask := h.mask
	if h.streamType == typeTrueHD {
		if mask = h.masks[1]; mask == 0 {
			mask = h.masks[0]
		}
	}
	stream.Layout = avutil.LayoutFromMask(mask)
	if !h.isVariable {
		stream.BitRate = h.peakRate
	}
	s.substreams = h.substreams
}

// sampleFormat returns the format of the decoded samples.
//
// Parameters:
//   - h: the header.
func sampleFormat(h *header) avutil.SampleFormat {
	if h.sampleBits[0] > 16 {
		return avutil.SampleS32
	}
	return avutil.SampleS16
}
