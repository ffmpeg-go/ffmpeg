// Copyright (C) 2004 Gildas Bazin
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

// Ported to Go from libavcodec/dca_parser.c in FFmpeg 9.1.

package dca

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "dca", Codecs: []avcodec.ID{avcodec.DTS}, New: func() avcodec.FrameParser { return new(parser) },
	})
}

// parserStep tells what a parser looks for.
type parserStep uint8

// These are the values of parserStep.
const (
	findStart         parserStep = iota // The first frame, or the next frame after an error.
	findSize                            // The size of the frame.
	findSubstream                       // An extension substream after a core frame.
	findSubstreamSize                   // The size of the extension substream.
	findEnd                             // The start of the next frame.
)

// parser finds the frames of a stream. A core frame and the extension substream after it are one frame.
type parser struct {
	avcodec.Combiner
	step      parserStep
	word      uint32 // The word at the start of the last frame, or zero.
	size      int    // The number of bytes after the start of the frame that the parser examined.
	frameSize int
	start     int // The number of bytes before the first frame.

	substream substream
	rateCode  int // The code for the sample rate of DTS Express, plus 1.
}

// marker returns the word at the start of a frame, or zero.
//
// Parameters:
//   - state: the last 8 bytes. The word of a core frame is 2 bytes before the end, because more bits after it are constant.
func marker(state uint64) uint32 {
	if uint32(state) == syncSubstream {
		return syncSubstream
	}
	return coreMarker(uint32(state>>16), uint16(state))
}

// coreMarker returns the first word of a core frame, or zero if the data is not the start of a core frame.
//
// Parameters:
//   - word: the first 4 bytes.
//   - next: the next 2 bytes.
func coreMarker(word uint32, next uint16) uint32 {
	switch {
	case word == syncCore && next&0xFC00 == 0xFC00, word == syncCoreLittle && next&0x00FC == 0x00FC,
		word == syncCore14 && next&0xFFF0 == 0x07F0, word == syncCore14Little && next&0xF0FF == 0xF007:
		return word
	}
	return 0
}

// substreamSize returns the size of an extension substream.
//
// Parameters:
//   - state: the last 8 bytes. They end 6 bytes after the synchronization word.
func substreamSize(state uint64) int {
	if state&(1<<37) != 0 {
		return int(state>>5&0xFFFFF) + 1
	}
	return int(state>>13&0xFFFF) + 1
}

// readSize reads the size of the frame if the state contains it.
func (p *parser) readSize() {
	core := func(needed int, state uint64) {
		if p.size != needed {
			return
		}
		p.frameSize, p.step = int(state>>4&0x3FFF)+1, findEnd
		if p.word == syncCore {
			p.step = findSubstream
		}
	}
	// pack removes the unused bits from two words with 14 bits.
	pack := func(state uint64) uint64 { return state&0x3FFF0000>>8 | state&0x3FFF>>6 }
	state := p.State64
	swapped := state&0xFF00FF00>>8 | state&0x00FF00FF<<8
	switch p.word {
	case syncCore:
		core(2, state)
	case syncCoreLittle:
		core(2, swapped)
	case syncCore14:
		core(4, pack(state))
	case syncCore14Little:
		core(4, pack(swapped))
	case syncSubstream:
		if p.size == 6 {
			p.frameSize, p.step = substreamSize(state), findEnd
		}
	}
}

// findEnd returns the position of the next frame. Refer to [avcodec.Combiner.Combine].
//
// Parameters:
//   - data: the bytes.
func (p *parser) findEnd(data []byte) int {
	for i, b := range data {
		p.size++
		p.State64 = p.State64<<8 | uint64(b)
		switch p.step {
		case findStart:
			word := marker(p.State64)
			if word == 0 || p.word != 0 && p.word != word && p.word != syncSubstream {
				continue
			}
			if p.word == 0 {
				p.start = p.size - markerSize(word)
			}
			p.word, p.size, p.step = word, 0, findSize
		case findSize:
			p.readSize()
		case findSubstreamSize:
			if p.size == p.frameSize+4 {
				p.frameSize += substreamSize(p.State64)
				p.step = findEnd
			}
		default:
			if p.step == findSubstream && uint32(p.State64) == syncSubstream && p.frameSize <= p.size+2 {
				p.frameSize, p.step = p.size+2, findSubstreamSize
				continue
			}
			if p.frameSize > p.size {
				continue
			}
			if word := marker(p.State64); word != 0 && (p.word == word || p.word == syncSubstream) {
				p.State64, p.size, p.step = 1<<64-1, 0, findStart
				return i + 1 - markerSize(word)
			}
		}
	}
	return avcodec.NotFound
}

// markerSize returns the number of bytes that the function marker examines.
//
// Parameters:
//   - word: the word at the start of the frame.
func markerSize(word uint32) int {
	if word == syncSubstream {
		return 4
	}
	return 6
}

// Parse implements [avcodec.FrameParser].
func (p *parser) Parse(parent *avcodec.Parser, stream *avcodec.Parameters, data []byte) (frame []byte, used int) {
	frame, used = p.Split(parent, data, p.findEnd)
	if len(frame) == 0 {
		return frame, used
	}
	if !parent.Complete {
		if len(frame) > p.start {
			frame = frame[p.start:]
		}
		p.start = 0
	}
	parent.Duration = 0
	if d, ok := p.describe(frame, stream.Profile.Known()); ok {
		if stream.SampleRate == 0 {
			stream.SampleRate = d.sampleRate
		}
		if d.profile != 0 {
			stream.Profile = avcodec.KnownGrade(d.profile)
		}
		parent.Duration = int(avutil.Rescale(int64(d.samples), int64(stream.SampleRate), int64(d.sampleRate), avutil.RoundNearest))
	}
	return frame, used
}

// description contains the properties of a frame.
type description struct {
	samples, sampleRate int
	profile             int // It is zero if the function did not examine it.
}

// describe reads the headers of a frame.
//
// Parameters:
//   - data: the frame.
//   - hasProfile: true if the profile of a stream with a core is not necessary.
func (p *parser) describe(data []byte, hasProfile bool) (d description, ok bool) {
	if len(data) < headerSize {
		return d, false
	}
	if binary.BigEndian.Uint32(data) == syncSubstream {
		return p.describeSubstream(data)
	}
	h, err := ParseHeader(data)
	if err != nil {
		return d, false
	}
	d.samples, d.sampleRate = h.Blocks*blockSize, h.SampleRate
	if hasProfile {
		return d, true
	}
	d.profile = profileUsual
	if h.hasExtension {
		switch h.extension {
		case extensionChannel, extensionChannels:
			d.profile = profileSurround
		case extensionWideBand:
			d.profile = profileWide
		}
	}
	size := (h.FrameSize + 3) &^ 3
	if len(data)-4 < size {
		return d, true
	}
	if data = data[size:]; binary.BigEndian.Uint32(data) != syncSubstream || p.substream.parse(data) != nil {
		return d, true
	}
	switch c := p.substream.asset.components; {
	case c&hasLossless != 0:
		d.profile = profileLossless
	case c&(hasResolution|hasChannels|hasWideBand) != 0:
		d.profile = profileResolution
	}
	return d, true
}

// describeSubstream reads the headers of a frame without a core.
//
// Parameters:
//   - data: the frame.
func (p *parser) describeSubstream(data []byte) (d description, ok bool) {
	if p.substream.parse(data) != nil {
		return d, false
	}
	a := &p.substream.asset
	switch {
	case a.components&hasExpress != 0:
		r := bitio.NewReader(a.express.of(data))
		if r.Bits(32) != syncExpress {
			return d, false
		}
		switch r.Bits(8) {
		case expressHeaderSync:
		case expressHeaderInit:
			p.rateCode = int(r.Bits(8)) + 1
		default:
			return d, false
		}
		code := p.rateCode - 1
		if code < 0 || code >= len(substreamRates) {
			return d, false
		}
		return description{1024 << rateRanges[code], substreamRates[code], profileExpress}, true
	case a.components&hasLossless != 0:
		r := bitio.NewReader(a.lossless.of(data))
		if r.Bits(32) != syncLossless || r.Bits(4) != 0 {
			return d, false
		}
		r.Skip(8)
		r.Skip(int(r.Bits(5)) + 1)
		r.Skip(4)
		size := r.Bits(4) + r.Bits(4)
		if size > 24 {
			return d, false
		}
		if a.sampleRate > 96000 {
			size++
		}
		return description{1 << size, a.sampleRate, profileLossless}, true
	}
	return d, false
}
