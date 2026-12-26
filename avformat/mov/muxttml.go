// TTML documents in MP4 files for the output
// Copyright (c) 2021 24i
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

// Ported to Go from libavformat/movenc_ttml.c and libavformat/movenc.c in FFmpeg 9.1.

package mov

import (
	"errors"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

const (
	// ttmlEncoderMark is at the start of the extradata if the packets are paragraphs from the encoder, and not documents.
	ttmlEncoderMark = "lavc-ttmlenc"
	// emptyTTML is the sample for a time without subtitles.
	emptyTTML = `<tt xml:lang="" xmlns="http://www.w3.org/ns/ttml" />`
)

// paragraphs collects the TTML paragraphs of a track. A file must have only one TTML document in each fragment, or in the full
// file if it has no fragments. Thus the paragraphs wait until the muxer writes the fragment.
type paragraphs struct {
	track *outputTrack
	queue []*avcodec.Packet
}

// timeRange is a part of a track, in the time units of the track.
type timeRange struct{ start, end int64 }

// newParagraphs returns the queue for the paragraphs of a track. The result is nil if the packets are complete documents.
//
// Parameters:
//   - t: the track.
func newParagraphs(t *outputTrack) *paragraphs {
	if !strings.HasPrefix(string(t.format.Extradata), ttmlEncoderMark) {
		return nil
	}
	return &paragraphs{track: t}
}

// add keeps a paragraph for the next document.
//
// Parameters:
//   - p: the paragraph.
func (q *paragraphs) add(p *avcodec.Packet) error {
	if p.PTS == avutil.NoTimestamp {
		return errors.New("a TTML paragraph must have a presentation time")
	}
	q.queue = append(q.queue, p.Share())
	return nil
}

// writeDocuments writes the TTML document of each track that has paragraphs.
func (m *muxer) writeDocuments() error {
	for _, t := range m.tracks[:m.streams] {
		if t.paragraphs == nil || len(t.samples) > 0 {
			continue
		}
		isEmpty := len(t.paragraphs.queue) == 0
		p, err := m.document(t.paragraphs)
		if err != nil {
			return err
		}
		if isEmpty && p.Duration == 0 {
			continue
		}
		t.endExact = true
		if err := m.writeSample(t, p); err != nil {
			return err
		}
	}
	return nil
}

// otherTracks finds the part of the file that the present fragment of the other tracks contains.
//
// Parameters:
//   - t: the track with the subtitles.
//
// The second result is false if the start is not known.
func (m *muxer) otherTracks(t *outputTrack) (timeRange, bool) {
	r := timeRange{t.end, t.end}
	for _, other := range m.tracks[:m.streams] {
		if other.paragraphs != nil || other.start == avutil.NoTimestamp || len(other.samples) == 0 {
			continue
		}
		first := &other.samples[0]
		start := avutil.RescaleTime(first.dts+int64(first.offset), other.stream.TimeBase, t.stream.TimeBase)
		switch {
		case r.start == avutil.NoTimestamp:
			r.start = start
		case start >= t.end:
			r.start = min(r.start, start)
		}
		r.end = max(r.end, avutil.RescaleTime(other.end, other.stream.TimeBase, t.stream.TimeBase))
	}
	return r, r.start != avutil.NoTimestamp
}

// document makes a packet with a TTML document from the paragraphs that wait.
//
// Parameters:
//   - q: the paragraphs. Those that are after the present fragment stay in the queue.
func (m *muxer) document(q *paragraphs) (*avcodec.Packet, error) {
	var part timeRange
	limited := false
	if m.has(fragmented) {
		part, limited = m.otherTracks(q.track)
	}
	data := []byte(emptyTTML)
	if len(q.queue) > 0 {
		var ready []*avcodec.Packet
		if limited {
			ready = q.take(part, m.warn)
		} else {
			ready, q.queue = q.queue, nil
			part = q.track.rangeOf(ready)
		}
		var err error
		if data, err = m.joinParagraphs(q.track, ready, part.start); err != nil {
			return nil, err
		}
	} else if !limited {
		part = timeRange{}
	}
	p := &avcodec.Packet{Stream: q.track.stream.Index, PTS: part.start, DTS: part.start, Duration: part.end - part.start, Key: true}
	p.SetBuffer(nil, data)
	return p, nil
}

// rangeOf returns the range from the end of the track to the end of the last paragraph.
//
// Parameters:
//   - list: the paragraphs.
func (t *outputTrack) rangeOf(list []*avcodec.Packet) (r timeRange) {
	if t.start != avutil.NoTimestamp {
		r.start = t.start + t.duration
	}
	r.end = r.start
	for _, p := range list {
		r.end = max(r.end, p.PTS+p.Duration)
	}
	return r
}

// take removes the paragraphs of a fragment from the queue. It divides a paragraph that continues in the next fragment.
//
// Parameters:
//   - part: the times of the fragment.
//   - warn: shows a message.
func (q *paragraphs) take(part timeRange, warn func(format string, values ...any)) (ready []*avcodec.Packet) {
	var later []*avcodec.Packet
	used := 0
	for _, p := range q.queue {
		if p.PTS+p.Duration < part.start {
			warn("Very late TTML packet in queue, dropping packet with pts: %d, duration: %d", p.PTS, p.Duration)
			p.Release()
			used++
			continue
		}
		if p.PTS >= part.end {
			break
		}
		used++
		if p.PTS < part.start {
			p.Duration -= part.start - p.PTS
			p.PTS = part.start
		}
		if p.PTS+p.Duration > part.end {
			length := part.end - p.PTS
			rest := p.Share()
			rest.PTS, rest.DTS, rest.Duration = part.end, part.end, p.Duration-length
			later = append(later, rest)
			p.Duration = length
		}
		ready = append(ready, p)
	}
	q.queue = append(later, q.queue[used:]...)
	return ready
}

// joinParagraphs writes a TTML document with the muxer for TTML files.
//
// Parameters:
//   - t: the track.
//   - list: the paragraphs. The function releases them.
//   - start: the time of the sample.
func (m *muxer) joinParagraphs(t *outputTrack, list []*avcodec.Packet, start int64) ([]byte, error) {
	defer func() {
		for _, p := range list {
			p.Release()
		}
	}()
	format, err := avformat.MuxerByName("ttml")
	if err != nil {
		return nil, err
	}
	inner := m.out.Nested(format)
	inner.AddStream(*t.format, t.stream.TimeBase)
	if err := m.out.StartNested(inner, map[string]string{}); err != nil {
		return nil, err
	}
	for _, p := range list {
		if t.format.Tag == tagTTMLISM {
			// In Smooth Streaming, the times of a document start at its sample.
			p.PTS -= start
			p.DTS = p.PTS
		}
		p.Stream = 0
		p.Rescale(t.stream.TimeBase, inner.Streams[0].TimeBase)
		if err := inner.WritePacket(p); err != nil {
			return nil, err
		}
	}
	if err := inner.Finish(); err != nil {
		return nil, err
	}
	return slices.Clone(inner.Writer.Contents()), nil
}
