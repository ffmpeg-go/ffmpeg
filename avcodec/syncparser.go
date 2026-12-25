// Common parser for AAC and AC-3
// Copyright (c) 2003 Fabrice Bellard
// Copyright (c) 2003 Michael Niedermayer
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

// Ported to Go from libavcodec/aac_ac3_parser.c in FFmpeg 9.1.

package avcodec

// SyncParser finds frames that start with a synchronization word and contain their size. Parsers embed it.
type SyncParser struct {
	Combiner

	// HeaderSize is the number of bytes that are necessary to find the size of a frame.
	HeaderSize int

	// Sync examines a header.
	//
	// Parameters:
	//   - state: the last 8 bytes. The header is at the end.
	//
	// The result size is the size of the frame, or 0 if this is not a header. The result needHeader tells that the
	// parser must find the next header before it knows that the frame is complete. If isStart is false, the data belongs to the
	// frame before it.
	Sync func(state uint64) (size int, needHeader, isStart bool)

	left       int // The number of bytes that remain in the frame.
	needHeader bool
	state      uint64
}

// Find examines the next bytes of a stream.
//
// Parameters:
//   - p: the parser.
//   - data: refer to [FrameParser].
//
// The results frame and used are those of [FrameParser]. The frame is empty if it is not complete. The result hasHeader tells
// that the call found the header of a frame, thus the caller must examine it.
func (s *SyncParser) Find(p *Parser, data []byte) (frame []byte, used int, hasHeader bool) {
	if p.Complete {
		return data, len(data), true
	}
	next := NotFound
	for s.left <= len(data) {
		if s.left > 0 && !s.needHeader {
			next, s.left = s.left, 0
			break
		}
		size, isStart, i := 0, false, s.left
		for ; i < len(data); i++ {
			s.state = s.state<<8 | uint64(data[i])
			var needHeader bool
			if size, needHeader, isStart = s.Sync(s.state); size > 0 {
				s.needHeader = needHeader
				break
			}
		}
		if size == 0 {
			break
		}
		hasHeader, s.state = true, 0
		i -= s.HeaderSize - 1
		s.left = size
		if isStart && s.Buffered()+i > 0 {
			next = i
			s.left += min(i, 0)
			break
		}
		s.left += i // The header is at the start of the data, or its data belongs to the present frame.
	}
	frame, complete := s.Combine(next, data)
	if !complete {
		s.left -= min(s.left, len(data))
		return nil, len(data), false
	}
	if next == NotFound {
		next = 0
	}
	return frame, next, hasHeader
}
