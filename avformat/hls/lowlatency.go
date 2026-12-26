// Low-latency playlists of HTTP Live Streaming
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

package hls

import (
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/attributes"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
	"github.com/avsuite-go/ffmpeg/internal/fetch"
)

// A server for a low delay divides the segments into parts, and publishes each part immediately. It also delays its answer to a request for a
// playlist until the playlist has the part that the program asks for. FFmpeg ignores the parts. Refer to draft-pantos-hls-rfc8216bis.

// part is a piece of a segment.
type part struct {
	span
	duration    int64 // In microseconds.
	independent bool  // The part has a key frame.
	missing     bool  // The server does not have the part.
}

// delivery tells how the server publishes the parts.
type delivery struct {
	partTarget int64    // The largest duration of a part in microseconds, or zero if the segments have no parts.
	holdBack   int64    // The preferred distance from the end of the playlist, in microseconds.
	blocks     bool     // The server delays a playlist until it has a new part.
	incomplete *segment // The segment after the last complete one, or nil. Only its parts are available.
	hint       *span    // The next part, or nil. The server delays its answer until it has the part.
}

// readDelivery reads the tags for a low delay. It ignores all other tags.
//
// Parameters:
//   - name, value: refer to [parser.tag].
func (p *parser) readDelivery(name, value string) error {
	switch name {
	case "EXT-X-SERVER-CONTROL", "EXT-X-PART-INF", "EXT-X-PART", "EXT-X-PRELOAD-HINT":
	default:
		return nil
	}
	m, values := p.list(), attributes.Parse(value)
	duration := func(name string) int64 {
		const longest = 1000 // One segment cannot be longer in practice. The limit prevents overflows.
		seconds := cscan.Float(values[name])
		if !(seconds > 0) {
			return 0
		}
		return int64(min(seconds, longest) * second)
	}
	switch name {
	case "EXT-X-SERVER-CONTROL":
		m.holdBack, m.blocks = duration("part-hold-back"), values["can-block-reload"] == "YES"
	case "EXT-X-PART-INF":
		m.partTarget = duration("part-target")
	case "EXT-X-PART":
		s := part{
			span:     span{address: avformat.ResolveAddress(p.base, values["uri"]), size: -1, protection: p.protect()},
			duration: duration("duration"), independent: values["independent"] == "YES", missing: values["gap"] == "YES",
		}
		if text := values["byterange"]; text != "" {
			if n := len(p.parts); n > 0 && p.parts[n-1].size >= 0 {
				s.offset = p.parts[n-1].offset + p.parts[n-1].size
			}
			if err := p.readRange(text, &s.offset, &s.size); err != nil {
				return err
			}
		}
		p.parts = append(p.parts, s)
	case "EXT-X-PRELOAD-HINT":
		// If the hint is a part of a file, its size is not known. Then the program waits for the next playlist.
		if values["type"] == "PART" && values["uri"] != "" && values["byterange-start"] == "" {
			m.hint = &span{address: avformat.ResolveAddress(p.base, values["uri"]), size: -1, protection: p.protect()}
		}
	}
	return nil
}

// endDelivery puts the last parts of the file into the incomplete segment.
func (p *parser) endDelivery() {
	m := p.media
	if p.finished {
		m.hint = nil
		return
	}
	if len(p.parts) == 0 && m.hint == nil {
		return
	}
	s := &segment{header: p.header, parts: p.parts, span: span{size: -1, protection: p.protect()}}
	for i := range s.parts {
		s.duration += s.parts[i].duration
	}
	m.incomplete = s
}

// has tells if a part is available, or if its segment is complete.
//
// Parameters:
//   - number: the number of the segment.
//   - index: the index of the part.
func (pl *playlist) has(number int64, index int) bool {
	if number != pl.end() || pl.incomplete == nil {
		return number < pl.end()
	}
	return index < len(pl.incomplete.parts) || pl.hint != nil && *pl.hint != pl.usedHint && *pl.hint != pl.badHint
}

// awaitPart waits until a part is available, or until its segment is complete. The error is io.EOF if this never occurs.
//
// Parameters:
//   - number: the number of the segment.
//   - index: the index of the part.
func (pl *playlist) awaitPart(number int64, index int) error {
	for reloads := 0; !pl.has(number, index); reloads++ {
		if pl.finished || reloads >= pl.load.reloads {
			return io.EOF
		}
		address := pl.address
		if pl.blocks {
			address = addDirectives(address, number, index)
		}
		started := time.Now()
		err := pl.reloadFrom(address)
		if err != nil && pl.load.Access.Context.Err() == nil {
			pl.warn("Failed to reload playlist %d: %v", pl.index, err)
			return err
		}
		if err == nil && (pl.finished || pl.has(number, index)) {
			continue
		}
		// The server has no new data, or it answers without a delay.
		select {
		case <-pl.load.Access.Context.Done():
			return pl.load.Access.Context.Err()
		case <-time.After(time.Until(started.Add(time.Duration(pl.partTarget) * time.Microsecond / 2))):
		}
	}
	return nil
}

// awaitWithParts waits until the current segment has a minimum of one part. Refer to [playlist.await].
func (pl *playlist) awaitWithParts() error {
	if time.Since(pl.loaded) >= pl.interval() {
		if err := pl.reload(); err != nil {
			pl.warn("Failed to reload playlist %d: %v", pl.index, err)
			return err
		}
	}
	pl.skipExpired()
	if err := pl.awaitPart(pl.current, 0); err != nil {
		return err
	}
	pl.skipExpired()
	return nil
}

// addDirectives asks the server to delay the playlist until it has a part.
//
// Parameters:
//   - address: the address of the playlist.
//   - number: the number of the segment.
//   - index: the index of the part.
func addDirectives(address string, number int64, index int) string {
	mark := "?"
	if strings.Contains(address, "?") {
		mark = "&"
	}
	address, _, _ = strings.Cut(address, "#")
	return address + mark + "_HLS_msn=" + strconv.FormatInt(number, 10) + "&_HLS_part=" + strconv.Itoa(index)
}

// startNearEnd goes to a part with a key frame near the end of a live stream. The result is the duration from this part to the end in
// microseconds.
//
// Parameters:
//   - least: the smallest duration in microseconds. If the server needs a larger distance, this has priority.
func (pl *playlist) startNearEnd(least int64) (distance int64) {
	const usualParts = 3 // The distance from the end if the server does not give it.
	if pl.holdBack == 0 {
		pl.holdBack = usualParts * pl.partTarget
	}
	least = max(least, pl.holdBack)
	pl.firstPart = 0
	for pl.current = pl.end(); pl.current >= pl.sequence; pl.current-- {
		s := pl.at(pl.current)
		if s == nil {
			continue // All segments are complete.
		}
		for i, p := range slices.Backward(s.parts) {
			if distance += p.duration; distance >= least && p.independent && !p.missing {
				pl.firstPart = i
				return distance
			}
		}
		if len(s.parts) == 0 {
			distance += s.duration
		}
		if distance >= least {
			return distance // A segment usually starts with a key frame.
		}
	}
	pl.current = pl.sequence
	return distance
}

// openParts opens a segment that is not complete, or a segment without its first parts.
//
// Parameters:
//   - segment: the current segment.
func (s *source) openParts(segment *segment) {
	if s.first < 0 {
		for i := range min(s.firstPart, len(segment.parts)) {
			s.skipped += segment.parts[i].duration
		}
	}
	s.open = fetch.NewPart(&partReader{playlist: s.playlist, number: s.current, index: s.firstPart})
	s.firstPart = 0
}

// partReader gives the parts of one segment as one file. If the segment is not complete, it waits for the next part.
type partReader struct {
	avformat.NotSeekable
	*playlist
	number int64
	index  int         // The index of the next part.
	open   *fetch.Part // The part that the program reads, or nil.
}

// Read implements [avformat.Resource].
func (r *partReader) Read(b []byte) (int, error) {
	for {
		if r.open == nil {
			if err := r.openNext(); err != nil {
				return 0, err
			}
			continue
		}
		n, err := r.open.Read(b)
		if n > 0 {
			return n, nil
		}
		if err != nil {
			if err != io.EOF {
				r.warn("A part of segment %d of playlist %d is not complete: %v", r.number, r.playlist.index, err)
			}
			r.Close()
		}
	}
}

// openNext waits for the next part, and opens it. The error is io.EOF at the end of the segment.
func (r *partReader) openNext() error {
	if err := r.awaitPart(r.number, r.index); err != nil {
		return err
	}
	s := r.at(r.number)
	if s == nil {
		r.warn("segment %d of playlist %d expired before its end", r.number, r.playlist.index)
		return io.EOF
	}
	if r.index >= len(s.parts) {
		if r.number < r.end() {
			return io.EOF
		}
		hint := *r.hint
		var err error
		if r.open, err = r.load.openPart(&hint, -1); err != nil {
			r.open, r.badHint = nil, hint
			return r.load.Access.Context.Err() // The next playlist has the part.
		}
		r.usedHint = hint
		r.index++
		return nil
	}
	p := &s.parts[r.index]
	r.index++
	if p.missing || p.span == r.usedHint {
		return nil
	}
	var err error
	if r.open, err = r.load.openPart(&p.span, p.offset+p.size); err != nil {
		r.open = nil
		r.warn("Failed to open part %d of segment %d of playlist %d: %v", r.index-1, r.number, r.playlist.index, err)
		return r.load.Access.Context.Err()
	}
	return nil
}

// Write implements [avformat.Resource].
func (r *partReader) Write([]byte) (int, error) { return 0, avutil.ErrUnsupported }

// Close implements [avformat.Resource].
func (r *partReader) Close() error {
	if r.open == nil {
		return nil
	}
	err := r.open.Close()
	r.open = nil
	return err
}
