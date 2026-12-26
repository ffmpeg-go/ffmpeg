// VC-1 parser
// Copyright (c) 2006-2007 Konstantin Shishkov
// Copyright (c) 2006-2007 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/vc1_parser.c in FFmpeg 9.1.

package vc1

import (
	"bytes"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "vc1", Codecs: []avcodec.ID{avcodec.VC1},
		New: func() avcodec.FrameParser {
			return &parser{header: header{isFirst: true, stopsEarly: true}, headerBytes: make([]byte, 0, headerSize)}
		},
	})
}

// headerSize is the number of bytes of a header that the parser reads.
const headerSize = 37

// parser finds the pictures in a stream of the advanced profile.
type parser struct {
	header
	combiner    avcodec.Combiner
	code        byte   // The last byte of the start code before the present unit.
	headerBytes []byte // The start of the present unit, without the bytes that prevent start codes.
	matched     int    // The number of bytes of the start code 0, 0, 1 before the present position.
	skipped     int    // The next call starts after this number of bytes, because the call before it examined them.
	hasPicture  bool   // The frame contains a picture.
	isOpen      bool   // The parser examined the header of the file.
}

// Parse implements [avcodec.FrameParser].
func (m *parser) Parse(p *avcodec.Parser, stream *avcodec.Parameters, data []byte) ([]byte, int) {
	const codeSize, leastExtradata = 4, 16
	m.stream = stream
	if !m.isOpen {
		m.isOpen = true
		p.Picture = avutil.PictureUnknown // It stays unknown if the packets have no start codes.
		if len(stream.Extradata) >= leastExtradata {
			_, _, _ = m.readExtradata(stream.Extradata) // Without a correct header, the headers in the stream are sufficient.
		}
	}
	next := m.findEnd(p, data)
	if p.Complete {
		m.skipped = codeSize
		return data, len(data)
	}
	frame, complete := m.combiner.Combine(next, data)
	if !complete {
		m.skipped = 0
		return nil, len(data)
	}
	m.skipped = codeSize
	if next != avcodec.NotFound {
		m.skipped += min(next, 0) // The start code began in the data of the last call.
	}
	return frame, next
}

// findEnd returns the position of the end of the frame, or [avcodec.NotFound]. It reads the headers that it finds.
//
// Parameters:
//   - p: the parser.
//   - data: the bytes after those of the last call. They are empty at the end of the stream.
func (m *parser) findEnd(p *avcodec.Parser, data []byte) int {
	if m.hasPicture && len(data) == 0 {
		m.readUnit(p)
		return 0
	}
	for i := m.skipped; i < len(data); {
		used, isCode := m.collect(data[i:])
		i += used
		if p.Complete && len(m.headerBytes) == headerSize && m.code == codeFrame&0xFF {
			m.readUnit(p)
			m.headerBytes = m.headerBytes[:0]
			break // The remaining data has nothing of interest.
		}
		if !isCode && len(m.headerBytes) == headerSize {
			used, isCode = m.findCode(data[i:])
			i += used
		}
		if !isCode {
			continue
		}
		m.readUnit(p)
		m.code, m.headerBytes = data[i-1], m.headerBytes[:0]
		if p.Complete {
			continue
		}
		switch isPicture := m.code == codeFrame&0xFF; {
		case !m.hasPicture:
			m.hasPicture = isPicture || m.code == codeField&0xFF
		case m.code != codeField&0xFF && m.code != codeSlice&0xFF && m.code != codeEnd&0xFF:
			m.hasPicture = isPicture
			return i - 4
		}
	}
	return avcodec.NotFound
}

// collect copies the start of a unit, until there are sufficient bytes for the header. It returns the number of bytes that it
// examined. It also returns true if the last one of them completes a start code.
//
// Parameters:
//   - data: the bytes after those of the last call.
func (m *parser) collect(data []byte) (used int, isCode bool) {
	for i, b := range data {
		if len(m.headerBytes) == headerSize {
			return i, false
		}
		if m.matched == 2 && b == 3 { // This byte prevents a start code. It is not a part of the header.
			m.matched = 0
			continue
		}
		m.headerBytes = append(m.headerBytes, b)
		if m.match(b) {
			return i + 1, true
		}
	}
	return len(data), false
}

// match examines a byte. It returns true if this byte is the last one of a start code.
//
// Parameters:
//   - b: the byte.
func (m *parser) match(b byte) bool {
	switch {
	case m.matched == 3:
		m.matched = 0
		return true
	case b == 0:
		m.matched = min(m.matched+1, 2)
	case b == 1 && m.matched == 2:
		m.matched = 3
	default:
		m.matched = 0
	}
	return false
}

// findCode finds the next start code. The results are the same as those of collect.
//
// Parameters:
//   - data: the bytes after those of the last call.
func (m *parser) findCode(data []byte) (used int, isCode bool) {
	for i := 0; i < len(data); i++ {
		if m.matched == 0 {
			zero := bytes.IndexByte(data[i:], 0)
			if zero < 0 {
				break
			}
			i += zero
		}
		if m.match(data[i]) {
			return i + 1, true
		}
	}
	return len(data), false
}

// readUnit reads the header in the present unit.
//
// Parameters:
//   - p: the parser. The function sets the fields that describe the frame.
func (m *parser) readUnit(p *avcodec.Parser) {
	r := bitio.NewReader(m.headerBytes)
	switch m.code {
	case codeSequence & 0xFF:
		_ = m.sequence.read(&r) // The parser continues after an error, because the next header can be correct.
	case codeEntryPoint & 0xFF:
		_ = m.readEntryPoint(&r)
	case codeFrame & 0xFF:
		m.readPicture(p, &r)
	}
	p.Format = avutil.PixelNone
	if m.hasFormat {
		p.Format = avutil.PixelFormatYUV420P
	}
	if s := m.stream; s.Width != 0 && s.Height != 0 {
		p.Width, p.Height = s.Width, s.Height
		p.CodedWidth, p.CodedHeight = (s.Width+15)&^15, (s.Height+15)&^15
	}
}

// readPicture reads the header of a picture.
//
// Parameters:
//   - p: the parser. The function sets the fields that describe the frame.
//   - r: the header.
func (m *parser) readPicture(p *avcodec.Parser, r *bitio.Reader) {
	read := m.header.read
	if m.profile == profileAdvanced {
		read = m.header.readAdvanced
	}
	if read(r) != nil {
		return
	}
	p.Picture = m.kind
	if m.isBackward() {
		p.Picture = avutil.PictureB
	}
	p.RepeatPict, p.Order = 0, avcodec.FieldProgressive
	if !m.hasDisplayFlags {
		return
	}
	p.RepeatPict = 1 + 2*m.repeats
	if m.repeatsField {
		p.RepeatPict = 2
	}
	if m.isInterlaced {
		p.Order = avcodec.FieldBottomBottom
		if m.isTopFirst {
			p.Order = avcodec.FieldTopTop
		}
	}
}
