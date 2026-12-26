// TAK parser
// Copyright (c) 2012 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/tak_parser.c in FFmpeg 9.1.

package tak

import (
	"bytes"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil/crc"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// checksums is the checksum of the headers and of the frames.
var checksums = crc.IEEE24

func init() {
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "tak", Codecs: []avcodec.ID{"tak"}, New: func() avcodec.FrameParser { return new(parser) },
	})
}

const (
	searchStep = 4096 // The number of bytes that the parser adds before it looks for a header.
	leastRest  = 8    // At the end of the stream, a header needs this number of bytes.
)

// parser finds the limits of the frames. A frame ends at the next header with a correct checksum.
type parser struct {
	header  header
	buffer  []byte // The bytes of the frame that came before this call.
	next    int    // The position in the buffer where the search continues.
	started bool   // The parser found the first header of the frame.
	size    int    // The number of bytes in the buffer that the last call returned.
}

// Parse implements [avcodec.FrameParser].
func (p *parser) Parse(parent *avcodec.Parser, _ *avcodec.Parameters, data []byte) (frame []byte, used int) {
	if parent.Complete {
		return data, len(data)
	}
	p.buffer = p.buffer[:copy(p.buffer, p.buffer[p.size:])]
	p.size = 0
	before, needed := len(p.buffer), longestHeader
	if len(data) == 0 {
		needed = leastRest
	}
	for {
		added := min(len(data)-(len(p.buffer)-before), searchStep)
		p.buffer = append(p.buffer, data[len(p.buffer)-before:][:added]...)
		if end := p.search(parent, needed); end > 0 {
			// The caller gives the bytes after the frame again, unless they came before this call.
			p.buffer = p.buffer[:max(end, before)]
			p.size, p.next, p.started = end, 0, false
			return p.buffer[:end], end - before
		}
		if added == 0 {
			break
		}
	}
	if len(data) > 0 {
		return nil, len(data)
	}
	p.size = len(p.buffer)
	p.next, p.started = 0, false
	return p.buffer, 0
}

// search looks for headers in the buffer. It returns the position of the second one, which is the end of the frame, or -1.
//
// Parameters:
//   - parent: the function writes the description of the frame to it.
//   - needed: the number of bytes that must follow the start of a header.
func (p *parser) search(parent *avcodec.Parser, needed int) int {
	for ; p.next+needed <= len(p.buffer); p.next++ {
		rest := p.buffer[p.next:]
		distance := bytes.Index(rest[:len(rest)-needed+2], []byte{syncWord & 0xFF, syncWord >> 8})
		if distance < 0 {
			p.next = len(p.buffer) - needed + 1
			break
		}
		p.next += distance
		rest = rest[distance:]
		r, h := bitio.NewLittleReader(rest), p.header
		if err := h.read(&r); err != nil || !isIntact(rest[:r.Position()/8]) {
			if !p.started {
				p.header = h
			}
			continue
		}
		if p.started {
			return p.next
		}
		p.started, p.header = true, h
		parent.Duration = h.samples()
		if parent.Key = avcodec.KeyNo; h.flags&flagInfo != 0 {
			parent.Key = avcodec.KeyYes
		}
	}
	return -1
}
