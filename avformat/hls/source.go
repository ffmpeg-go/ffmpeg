// Apple HTTP Live Streaming demuxer
// Copyright (c) 2010 Martin Storsjo
// Copyright (c) 2013 Anssi Hannula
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

// Ported to Go from libavformat/hls.c in FFmpeg 9.1.

package hls

import (
	"errors"
	"fmt"
	"io"

	"github.com/ffmpeg-go/ffmpeg/avformat"
	"github.com/ffmpeg-go/ffmpeg/avformat/id3"
	"github.com/ffmpeg-go/ffmpeg/avutil"
)

// source gives the segments of a playlist to the demuxer of their format, as one file without an end.
type source struct {
	avformat.NotSeekable
	*playlist
	pending []byte // The data that comes before the data of the open segment.
	open    *part  // The segment that the demuxer reads, or nil.

	// The program asks for the next segment before it needs the data. Thus the data can arrive during the present segment.
	next       *part
	nextNumber int64

	header *span // The header that the demuxer has. The demuxer gets a new header only after a change.
}

// Read implements [avformat.Resource].
func (s *source) Read(b []byte) (int, error) {
	for {
		if !s.isNeeded() {
			return 0, io.EOF
		}
		if len(s.pending) > 0 {
			n := copy(b, s.pending)
			s.pending = s.pending[n:]
			return n, nil
		}
		if s.open == nil {
			if err := s.openSegment(); err != nil {
				return 0, err
			}
			continue
		}
		n, err := s.open.Read(b)
		if n > 0 {
			return n, nil
		}
		if err != nil {
			s.endSegment(err)
		}
	}
}

// Write implements [avformat.Resource].
func (s *source) Write([]byte) (int, error) { return 0, avutil.ErrUnsupported }

// peek returns the next bytes and keeps them for the demuxer. The result is shorter if there is no more data.
//
// Parameters:
//   - size: the number of bytes.
func (s *source) peek(size int) []byte {
	data := make([]byte, 0, size)
	for len(data) < size {
		n, err := s.Read(data[len(data):size])
		data = data[:len(data)+n]
		if err != nil {
			break
		}
	}
	s.pending = append(data, s.pending...)
	return data
}

// openSegment waits for the current segment, and opens it. If a segment is not available, it uses the segment after it.
func (s *source) openSegment() error {
	for failures := 0; s.open == nil; {
		if err := s.await(); err != nil {
			return err
		}
		segment := s.at(s.current)
		if err := s.openHeader(segment.header); err != nil {
			return err
		}
		if s.next != nil && s.nextNumber == s.current {
			s.open, s.next = s.next, nil
			break
		}
		s.closeNext()
		var err error
		if s.open, err = s.load.openPart(&segment.span, s.requestEnd(s.current)); err == nil {
			break
		}
		s.open = nil
		if stopped := s.load.access.Context.Err(); stopped != nil {
			return stopped
		}
		s.warn("Failed to open segment %d of playlist %d: %v", s.current, s.index, err)
		if failures++; failures > s.load.retries {
			s.warn("Segment %d of playlist %d failed too many times, skipping", s.current, s.index)
			s.current++
			failures = 0
		}
	}
	if s.first < 0 {
		s.first = s.current
	}
	s.prepareNext()
	if s.clock != noClock {
		s.takeTags()
	}
	return nil
}

// requestEnd returns the end of the data to ask the server for. Consecutive parts of one file need only one request.
//
// Parameters:
//   - number: the number of the first segment.
func (s *source) requestEnd(number int64) int64 {
	last := s.at(number)
	for next := s.at(number + 1); next != nil && next.continues(last); next = s.at(number + 1) {
		last = next
		number++
	}
	return last.offset + last.size
}

// prepareNext asks a web server for the segment after the current one.
func (s *source) prepareNext() {
	next := s.at(s.current + 1)
	if !s.load.ahead || next == nil || next.method != unencrypted || !isWeb(next.address) || next.continues(s.at(s.current)) {
		return
	}
	var err error
	if s.next, err = s.load.openPart(&next.span, s.requestEnd(s.current+1)); err != nil {
		s.next = nil // The program tries again when it needs the segment.
		return
	}
	s.nextNumber = s.current + 1
}

// endSegment goes to the next segment.
//
// Parameters:
//   - err: the error at the end of the current segment. It is usually io.EOF.
func (s *source) endSegment(err error) {
	if err != io.EOF {
		s.warn("Segment %d of playlist %d is not complete: %v", s.current, s.index, err)
	}
	before, next := s.at(s.current), s.at(s.current+1)
	s.goTo(s.current + 1)
	if err == io.EOF && before != nil && next != nil && next.continues(before) && next.offset+next.size <= s.open.end {
		s.open.left = next.size
		return
	}
	s.open.Close()
	s.open = nil
}

// maxHeader is the largest size of the header for the segments.
const maxHeader = 1 << 20

// openHeader puts the header for the next segments before their data, if it is new.
//
// Parameters:
//   - header: the header, or nil.
func (s *source) openHeader(header *span) error {
	if sameSpan(header, s.header) {
		return nil
	}
	if s.header = nil; header == nil {
		return nil
	}
	file, err := s.load.openPart(header, header.offset+header.size)
	if err != nil {
		return fmt.Errorf("the header for the segments of playlist %d: %w", s.index, err)
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxHeader))
	if err != nil {
		return err
	}
	s.pending, s.header = append(s.pending, data...), header
	s.clock = noClock // Only segments without a container can have the clock in a tag.
	return nil
}

// takeTags removes the ID3 tags at the start of a segment. The demuxer must get the first tag only. The tags also contain the
// time of the segment.
func (s *source) takeTags() {
	limit := s.at(s.current).size
	if limit < 0 {
		limit = 1 << 20
	}
	var tags []byte
	for {
		start := make([]byte, id3.HeaderSize)
		n, _ := io.ReadFull(s.open, start)
		start = start[:n]
		if !id3.Match(start, "ID3") {
			s.pending = append(s.pending, start...)
			break
		}
		size := id3.Size(start)
		if int64(size) > limit {
			s.warn("Too large HLS ID3 tag (%d > %d bytes)", size, limit)
			s.pending = append(s.pending, start...)
			break
		}
		tag := append(start, make([]byte, size-n)...)
		read, err := io.ReadFull(s.open, tag[n:])
		if tags = append(tags, tag[:n+read]...); err != nil {
			break
		}
	}
	if len(tags) > 0 {
		s.useTags(tags)
	}
	if s.clock == unknownClock {
		s.clock = noClock
	}
}

// closeNext closes the segment that the program asked for too early.
func (s *source) closeNext() {
	if s.next != nil {
		s.next.Close()
		s.next = nil
	}
}

// Close implements [avformat.Resource].
func (s *source) Close() error {
	s.closeNext()
	if s.open == nil {
		return nil
	}
	err := s.open.Close()
	s.open = nil
	return err
}

// restart discards all data. The next segment starts with its header.
func (s *source) restart() error {
	s.pending, s.header = nil, nil
	return s.Close()
}

// errUnknownFormat is the error if the format of the segments is not known.
var errUnknownFormat = errors.New("the format of the segments is not known")
