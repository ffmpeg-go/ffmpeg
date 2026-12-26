// FLAC parser
// Copyright (c) 2010 Michael Chinen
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

// Ported to Go from libavcodec/flac_parser.c in FFmpeg 9.1.

package flac

import (
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil/crc"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "flac", Codecs: []avcodec.ID{ID}, New: func() avcodec.FrameParser { return newParser() },
	})
}

// These are the parameters of the search for frames.
const (
	maxLinks         = 4 // The number of headers after each header that the parser compares with it.
	minHeaders       = 10
	averageFrameSize = 8192
	maxHeaderSize    = 16
)

// These are the scores of the headers.
const (
	baseScore      = 10
	changedPenalty = 7
	crcPenalty     = 50
	notPenalized   = 100000
)

// candidate is a position in the data that looks like the header of a frame.
type candidate struct {
	frameHeader
	offset    int           // The position from the start of the buffer.
	penalties [maxLinks]int // The penalties for the next headers, if they follow directly after this one.
	score     int
	child     *candidate // The best next header.
}

// parser finds the frames in a stream. The start of a frame can also occur in the data of a different frame. Thus the
// parser keeps several headers, and it selects the sequence of headers that agree best.
type parser struct {
	headers  []*candidate // All headers in the buffer.
	best     *candidate   // The header with the best score.
	found    bool         // The last search found new headers.
	valid    bool         // The last call returned the data before best. Thus return best next.
	last     *frameHeader // The header of the last frame.
	ended    bool
	buffer   []byte
	start    int // The first byte in buffer that is still necessary.
	capacity int // The size of the memory in the C version, which has an effect on the end of the search.
}

// newParser makes a parser.
func newParser() *parser { return &parser{capacity: (minHeaders + 3) * averageFrameSize} }

// data returns the bytes that are still necessary.
func (p *parser) data() []byte { return p.buffer[p.start:] }

// write adds data to the buffer.
//
// Parameters:
//   - data: the data.
func (p *parser) write(data []byte) {
	if used := len(p.data()); p.capacity-used < len(data) {
		p.capacity += max(used, len(data))
	}
	if p.start > len(p.buffer)/2 {
		p.buffer = p.buffer[:copy(p.buffer, p.data())]
		p.start = 0
	}
	p.buffer = append(p.buffer, data...)
}

// validHeader reads the header of a frame, and the type of the first channel.
//
// Parameters:
//   - data: the data from the start of the header.
func validHeader(data []byte) (frameHeader, bool) {
	var padded [maxHeaderSize + 1]byte
	copy(padded[:], data)
	r := bitio.NewReader(padded[:])
	h, err := parseFrameHeader(&r, padded[:])
	if err != nil || r.Flag() {
		return h, false
	}
	kind := channelKind(r.Bits(6))
	return h, kind == constant || kind == verbatim || kind >= fixed && kind <= fixed+maxFixedOrder || kind >= filtered
}

// search finds the headers in the buffer.
//
// Parameters:
//   - first: the first position to examine.
func (p *parser) search(first int) {
	p.found = false
	data := p.data()
	for i := first; i <= len(data)-maxHeaderSize; i++ {
		if data[i] != 0xFF || data[i+1]&0xFE != 0xF8 {
			continue
		}
		if h, valid := validHeader(data[i:]); valid {
			c := &candidate{frameHeader: h, offset: i}
			fill(c.penalties[:], notPenalized)
			p.headers, p.found = append(p.headers, c), true
		}
	}
}

// changes returns the penalty for the differences between two headers.
//
// Parameters:
//   - h, next: the headers.
func (h *frameHeader) changes(next *frameHeader) int {
	penalty := 0
	if h.sampleRate != next.sampleRate {
		penalty += changedPenalty
	}
	if h.bitsPerRaw != next.bitsPerRaw {
		penalty += changedPenalty
	}
	if h.variable != next.variable {
		penalty += baseScore
	}
	if h.channels != next.channels {
		penalty += changedPenalty
	}
	return penalty
}

// follows tells if the number of a frame is the one after h.
//
// Parameters:
//   - next: the header of the frame.
func (h *frameHeader) follows(next *frameHeader) bool {
	if h.variable {
		return h.number+int64(h.blockSize) == next.number
	}
	return h.number+1 == next.number
}

// penalty calculates how improbable it is that a header follows directly after another one.
//
// Parameters:
//   - from, to: the indexes of the two headers.
func (p *parser) penalty(from, to int) int {
	header, child := p.headers[from], p.headers[to]
	penalty := header.changes(&child.frameHeader)
	expected := false // Other frames in the middle explain the difference.
	if child.number-header.number != int64(header.blockSize) && child.number != header.number+1 {
		frames, samples := header.number, header.number
		for _, c := range p.headers[from:to] {
			// Ignore the headers without a correct checksum.
			if slices.ContainsFunc(c.penalties[:], func(p int) bool { return p < crcPenalty }) {
				frames++
				samples += int64(c.blockSize)
			}
		}
		expected = penalty == 0 && (frames == child.number || samples == child.number)
		penalty += changedPenalty
	}
	check := penalty == 0 && !expected
	last := p.last
	if last == nil {
		last = &frameHeader{}
	}
	if last.variable == header.variable && last.follows(&header.frameHeader) {
		check = false
	}
	if !check && (penalty == 0 || expected) {
		return penalty
	}

	// Verify the checksum of the data between the headers, if this did not occur before.
	link := to - from - 1
	sum, inverted := uint32(1), false
	if known := header.penalties[link]; known < crcPenalty || known == notPenalized {
		first, end := header, child
		if link > 0 && header.penalties[link-1] >= crcPenalty {
			first, inverted = p.headers[to-1], true
		} else if link > 0 && p.headers[from+1].penalties[link-1] >= crcPenalty {
			end, inverted = p.headers[from+1], true
		}
		sum = crc.ANSI16.Update(0, p.data()[first.offset:end.offset])
	}
	if (sum == 0) == inverted {
		penalty += crcPenalty
	}
	return penalty
}

// calculateScores finds the header with the best sequence of headers after it.
func (p *parser) calculateScores() {
	best := -notPenalized
	for i := len(p.headers) - 1; i >= 0; i-- {
		h := p.headers[i]
		base := baseScore
		if p.last != nil {
			base -= p.last.changes(&h.frameHeader)
		}
		h.score = base
		for link := range min(maxLinks, len(p.headers)-1-i) {
			child := p.headers[i+1+link]
			if h.penalties[link] == notPenalized {
				h.penalties[link] = p.penalty(i, i+1+link)
			}
			if score := child.score - h.penalties[link]; baseScore+score > h.score {
				h.child, h.score = child, base+score
			}
		}
		if h.score >= best {
			p.best, best = h, h.score
		}
	}
}

// takeBest returns the frame of the best header.
//
// Parameters:
//   - parent: the function sets the duration and the time of the frame.
//   - stream: the format of the stream.
func (p *parser) takeBest(parent *avcodec.Parser, stream *avcodec.Parameters) (frame []byte, used int) {
	h := p.best
	end := len(p.data())
	if h.child != nil {
		end = h.child.offset
		used = end - len(p.data())
	}
	setLayout(stream, h.channels)
	stream.SampleRate = h.sampleRate
	parent.Duration = h.blockSize
	if parent.CodecTimes {
		if h.variable {
			parent.PTS = h.number
		} else if h.child != nil {
			parent.PTS = h.number * int64(h.blockSize)
		}
	}
	p.valid, p.last = false, &h.frameHeader
	return p.data()[h.offset:end], used
}

// removeLast removes the frame that the last call returned. The result is true if the next frame is known.
func (p *parser) removeLast() bool {
	if p.best == nil {
		return false
	}
	next := p.best.child
	if next == nil {
		p.headers = p.headers[slices.Index(p.headers, p.best)+1:]
		p.best = nil
		if p.ended {
			// The last frame contained all other data.
			p.headers, p.buffer, p.start = nil, nil, 0
		}
		return false
	}
	p.headers = p.headers[slices.Index(p.headers, next):]
	p.start += next.offset
	for _, h := range slices.Backward(p.headers) {
		h.offset -= next.offset
	}
	p.best = nil
	if len(p.headers) >= minHeaders {
		p.best = next
	}
	return p.best != nil
}

// Parse implements [avcodec.FrameParser].
func (p *parser) Parse(parent *avcodec.Parser, stream *avcodec.Parameters, data []byte) (frame []byte, used int) {
	if parent.Complete {
		if h, valid := validHeader(data); valid {
			parent.Duration = h.blockSize
			if stream.SampleRate == 0 {
				stream.SampleRate = h.sampleRate
			}
			if parent.CodecTimes {
				if parent.PTS = h.number; !h.variable {
					parent.PTS *= int64(h.blockSize)
				}
			}
		}
		return data, len(data)
	}
	if p.valid && p.best != nil && len(p.headers) >= minHeaders || p.removeLast() {
		return p.takeBest(parent, stream)
	}

	read, searched := 0, false
	for read < len(data) && len(p.headers) < minHeaders || len(data) == 0 && !p.ended {
		if len(p.data()) >= p.capacity && len(p.data())/averageFrameSize > len(p.headers)*20 {
			return nil, read // The data is probably not a FLAC stream.
		}
		var padding [maxHeaderSize]byte
		part := padding[:] // At the end, zeros let the parser examine the last bytes.
		if len(data) > 0 {
			desired := (minHeaders - len(p.headers) + 1) * averageFrameSize
			part = data[read:min(read+desired, len(data))]
			read += len(part)
		} else {
			p.ended = true
		}
		searched = true
		p.write(part)
		p.search(max(0, len(p.data())-len(part)-(maxHeaderSize-1)))
		if !p.ended && len(p.headers) < minHeaders {
			if read < len(data) {
				continue
			}
			return nil, read
		}
		if p.ended || p.found {
			p.calculateScores()
		}
		if p.ended {
			p.buffer = p.buffer[:len(p.buffer)-len(padding)]
		}
	}

	for _, h := range p.headers {
		if p.best == nil || h.score > p.best.score {
			p.best = h
		}
	}
	if p.best != nil && p.best.score <= 0 && (searched || len(data) == 0 || len(p.headers) < minHeaders) {
		p.best = nil
	}
	if p.best == nil {
		return nil, read
	}
	p.valid = true
	if p.best.offset > 0 {
		// Return the data before the first frame.
		parent.Duration = 0
		if len(data) == 0 {
			read = p.best.offset - len(p.data())
		}
		return p.data()[:p.best.offset], read
	}
	if len(data) == 0 {
		return p.takeBest(parent, stream)
	}
	return nil, read
}
