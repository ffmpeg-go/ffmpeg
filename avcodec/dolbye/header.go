// Dolby E parser
// Copyright (C) 2017 foo86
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

// Ported to Go from libavcodec/dolby_e_parse.c and libavcodec/dolby_e_parser.c in FFmpeg 9.1.

package dolbye

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	frameSamples  = 1792 // The number of samples of a channel in a frame.
	maxChannels   = 8
	syncBytes     = 3  // The number of bytes that contain the first word.
	configuration = 24 // The number of program configurations.
)

// The number of programs and channels for each program configuration.
var (
	programCounts = [configuration]int{2, 3, 2, 3, 4, 5, 4, 5, 6, 7, 8, 1, 2, 3, 3, 4, 5, 6, 1, 2, 3, 4, 1, 1}
	channelCounts = [configuration]int{8, 8, 8, 8, 8, 8, 8, 8, 8, 8, 8, 6, 6, 6, 6, 6, 6, 6, 4, 4, 4, 4, 8, 8}
)

// sampleRates contains the sample rate for each frame rate code. It is zero for a code that is not correct. A frame has the same
// duration as a picture of the video.
var sampleRates = [16]int{0, 42965, 43008, 44800, 53706, 53760}

func init() {
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "dolby_e", Codecs: []avcodec.ID{"dolby_e"}, New: func() avcodec.FrameParser { return new(parser) },
	})
}

// input reads the words of a packet. A word has 16, 20 or 24 bits. The parts of a packet can be encrypted with a key.
type input struct {
	data     []byte // The words that remain. The bits of a word are at the start of 2 or 3 bytes.
	wordBits int
	hasKey   bool
	buffer   []byte // The present part without encryption.
}

// header contains the data at the start of a packet.
type header struct {
	input
	configuration int
	channels      int
	programs      int
	rateCode      int
	sizes         [maxChannels]int // The number of words for each channel. The two halves of the frame have the same sizes.
	extensionSize int              // The number of words of the metadata after the first half.
	meterSize     int              // The number of words of the data for level meters.
	revisions     [maxChannels]int
	gains         [maxChannels][2]int // The codes of the gain at the start and at the end of the frame.
}

// part is a part of a packet without encryption.
type part struct {
	bitio.Reader
	padding int // The number of bits after the last word.
}

// left returns the number of bits that remain. It is negative after a read past the end.
func (p *part) left() int { return p.Left() - p.padding }

// wordBytes returns the number of bytes of a word.
func (in *input) wordBytes() int { return (in.wordBits + 7) / 8 }

// word returns one of the words that remain.
//
// Parameters:
//   - i: the position of the word.
func (in *input) word(i int) uint32 {
	size := in.wordBytes()
	v := uint32(0)
	for _, b := range in.data[i*size:][:size] {
		v = v<<8 | uint32(b)
	}
	return v >> (8*size - in.wordBits)
}

// skip ignores words. It returns false if there are not as many words.
//
// Parameters:
//   - words: the number of words.
func (in *input) skip(words int) bool {
	size := words * in.wordBytes()
	if size > len(in.data) {
		return false
	}
	in.data = in.data[size:]
	return true
}

// skipPart ignores a part with its key and the word after it. A part with a size of zero is not in the packet.
//
// Parameters:
//   - words: the size of the part.
func (in *input) skipPart(words int) bool {
	if words == 0 {
		return true
	}
	_, ok := in.key()
	return ok && in.skip(words+1)
}

// key reads the key for the next part. Without encryption, the key is zero.
func (in *input) key() (key uint32, ok bool) {
	if !in.hasKey {
		return 0, true
	}
	if len(in.data) < in.wordBytes() {
		return 0, false
	}
	key = in.word(0)
	return key, in.skip(1)
}

// part removes the encryption from the next words. It does not change the position.
//
// Parameters:
//   - words: the number of words.
//   - key: the key.
func (in *input) part(words int, key uint32) (p part, ok bool) {
	if words*in.wordBytes() > len(in.data) {
		return p, false
	}
	w := bitio.NewWriter(in.buffer[:0])
	for i := range words {
		w.Bits(in.wordBits, in.word(i)^key)
	}
	in.buffer = w.Bytes()
	return part{bitio.NewReader(in.buffer), len(in.buffer)*8 - words*in.wordBits}, true
}

// read reads the start of a packet. It returns false if the data is not correct.
//
// Parameters:
//   - data: the packet.
func (h *header) read(data []byte) bool {
	if len(data) < syncBytes {
		return false
	}
	switch sync := uint32(data[0])<<16 | uint32(data[1])<<8 | uint32(data[2]); {
	case sync&0xfffffe == 0x07888e:
		h.wordBits = 24
	case sync&0xffffe0 == 0x0788e0:
		h.wordBits = 20
	case sync&0xfffe00 == 0x078e00:
		h.wordBits = 16
	default:
		return false
	}
	h.data = data
	h.hasKey = h.word(0)&1 != 0
	h.skip(1)
	key, ok := h.key()
	if !ok {
		return false
	}
	first, ok := h.part(1, key)
	if !ok {
		return false
	}
	first.Skip(4)
	size := int(first.Bits(10))
	r, ok := h.part(size, key)
	return ok && size > 0 && h.readFields(&r) && r.left() >= 0 && h.skip(size+1)
}

// readFields reads the metadata of a packet.
//
// Parameters:
//   - r: the metadata.
func (h *header) readFields(r *part) bool {
	r.Skip(14)
	h.configuration = int(r.Bits(6))
	if h.configuration >= configuration {
		return false
	}
	h.channels, h.programs = channelCounts[h.configuration], programCounts[h.configuration]
	h.rateCode = int(r.Bits(4))
	if sampleRates[h.rateCode] == 0 || sampleRates[r.Bits(4)] == 0 {
		return false
	}
	r.Skip(88)
	for i := range h.channels {
		h.sizes[i] = int(r.Bits(10))
	}
	h.extensionSize, h.meterSize = int(r.Bits(8)), int(r.Bits(8))
	r.Skip(10 * h.programs)
	for i := range h.channels {
		h.revisions[i] = int(r.Bits(4))
		r.Skip(1)
		h.gains[i] = [2]int{int(r.Bits(10)), int(r.Bits(10))}
	}
	return true
}

// setFormat writes the properties of a stream.
//
// Parameters:
//   - stream: the format of the stream.
func (h *header) setFormat(stream *avcodec.Parameters) {
	stream.Layout = avutil.LayoutFromMask(map[int]uint64{4: 0x107, 6: 0x60f, 8: 0x63f}[h.channels])
	stream.SampleRate = sampleRates[h.rateCode]
	stream.SampleFormat = avutil.SampleFloatPlanar
}

// parser is the parser for Dolby E. Each packet of the file is one frame.
type parser struct{ header }

// Parse implements [avcodec.FrameParser].
func (p *parser) Parse(parent *avcodec.Parser, stream *avcodec.Parameters, data []byte) (frame []byte, used int) {
	if p.read(data) {
		parent.Duration = frameSamples
		p.setFormat(stream)
	}
	return data, len(data)
}
