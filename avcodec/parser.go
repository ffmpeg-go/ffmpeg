// Parsers of encoded streams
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

// Ported to Go from libavcodec/parser.c, libavcodec/parsers.c and libavcodec/parser.h in FFmpeg 9.1.

package avcodec

import (
	"bytes"
	"encoding/binary"
	"iter"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/registry"
)

// FrameParser contains the part of a parser that is different for each codec.
type FrameParser interface {
	// Parse examines the next bytes of a stream.
	//
	// Parameters:
	//   - p: the parser. The function sets its public fields for the frame that it found.
	//   - stream: the format of the stream. The function can correct it.
	//   - data: the bytes. They are empty at the end of the stream.
	//
	// The result frame is one full frame, or empty if the frame is not complete. It can use the memory of data.
	// The result used is the position in data of the first byte after the frame. It can be negative if an earlier call
	// already got the start of the next frame.
	//
	// If p.Complete is true, data contains one full frame. The function then returns data and its length.
	Parse(p *Parser, stream *Parameters, data []byte) (frame []byte, used int)
}

// Describer is a FrameParser that can find properties of the stream that are usually the result of the decoder. The program
// uses it for a codec without a decoder.
type Describer interface {
	// Describe sets the properties from the headers that the parser found.
	//
	// Parameters:
	//   - stream: the format of the stream.
	//
	// The result tells if VideoDelay is correct. If it is false, the program must examine more frames.
	Describe(stream *Parameters) bool
}

// OrderFinder is a decoder that finds VideoDelay from the order of the frames.
type OrderFinder interface {
	// DelayExact tells if VideoDelay is correct. If it is false, the program must decode more frames.
	DelayExact() bool
}

// SizeFinder is a decoder that finds the size of the pictures before it removes the invisible parts.
type SizeFinder interface {
	// CodedSize returns the size. It is zero before the first picture.
	CodedSize() (width, height int)
}

// ParserDescriptor describes a parser.
type ParserDescriptor struct {
	Name   string // The name in FFmpeg, such as "aac".
	Codecs []ID

	// New makes a parser for one stream.
	New func() FrameParser
}

var parsers registry.Registry[ParserDescriptor]

// RegisterParser adds a parser. Call it only from an init function.
func RegisterParser(d *ParserDescriptor) { parsers.Add(d.Name, d) }

// Parsers returns all parsers in the order of their names.
func Parsers() iter.Seq[*ParserDescriptor] { return parsers.All() }

// KeyState tells if a decoder can start with a frame.
type KeyState int8

const (
	KeyUnknown KeyState = iota // Use the type of the picture.
	KeyNo
	KeyYes
)

// Unset is the value of the fields SyncPoint, SyncDistance and DisplayDelay of a [Parser] that are not known.
const Unset = math.MinInt32

// parserTimes is the number of packets for which a parser remembers the times.
const parserTimes = 4

// packetTimes contains the information about a packet that went to a parser.
type packetTimes struct {
	offset, end   int64 // The limits of the packet, in bytes from the start of the stream.
	pts, dts, pos int64
}

// Parser finds the frames in a stream and calculates their times. It can also read only the headers of full frames.
//
// The caller sets Complete, Once and CodecTimes. The [FrameParser] sets the fields that describe a frame.
type Parser struct {
	Descriptor *ParserDescriptor

	Complete   bool // Each call has one full frame. The parser reads only the headers.
	Once       bool // The parser is only for the first frame.
	CodecTimes bool // The stream has its own times.

	TimeBase avutil.Rational // The unit of the times of the packets, if it is known.

	// These fields describe the last frame.
	PTS, DTS   int64 // The times of the packet that contains the start of the frame, or avutil.NoTimestamp.
	Position   int64 // The position of that packet in the file, or -1.
	Offset     int64 // The number of bytes between the start of that packet and the frame.
	Frame      int64 // The position of the frame in the stream.
	Picture    avutil.PictureType
	Key        KeyState
	Duration   int // The number of samples or of units of the time base. Zero if it is not known.
	RepeatPict int // The number of extra fields to show the picture.
	Structure  PictureStructure
	Order      FieldOrder
	Number     int                // The number of the picture in the output order.
	Format     avutil.PixelFormat // The format of the decoded frames, or avutil.PixelNone.

	// These fields are for streams with exact times in the codec, such as H.264. The value can be Unset.
	SyncPoint    int // It is larger than zero for a frame at which the calculation of the decoding time starts.
	SyncDistance int // The number of units from the synchronization point.
	DisplayDelay int // The difference between the presentation time and the decoding time.

	Width, Height           int
	CodedWidth, CodedHeight int

	LastPTS, LastDTS, LastPosition int64 // The values for the frame before this one.

	parser  FrameParser
	times   [parserTimes]packetTimes
	current int   // The index of the last packet in times.
	offset  int64 // The number of bytes that the parser examined.
	next    int64 // The position of the next frame.
	fetch   bool  // The next call starts a new frame.
	started bool
}

// NewParser makes a parser for a codec. The result is nil if the port does not have a parser for it.
//
// Parameters:
//   - id: the codec.
func NewParser(id ID) *Parser {
	for d := range parsers.All() {
		if slices.Contains(d.Codecs, id) {
			return &Parser{
				Descriptor: d, parser: d.New(), fetch: true, Picture: avutil.PictureI, Position: -1,
				SyncPoint: Unset, SyncDistance: Unset, DisplayDelay: Unset, Format: avutil.PixelNone,
			}
		}
	}
	return nil
}

// Next returns the position after the last frame, in the same units as the position that the first call of Parse got.
func (p *Parser) Next() int64 { return p.next }

// Describe gives the stream the properties that a decoder usually finds. Refer to [Describer].
//
// Parameters:
//   - stream: the format of the stream.
func (p *Parser) Describe(stream *Parameters) bool {
	d, ok := p.parser.(Describer)
	return ok && d.Describe(stream)
}

// FetchTimes finds the times of the packet that contains a position. A FrameParser calls it when a frame does not start
// at the usual position.
//
// Parameters:
//   - offset: the position, in bytes from the start of the data of the present call.
//   - remove: true if no other frame can use the times.
//   - fuzzy: true to keep the present times if the packet has none.
func (p *Parser) FetchTimes(offset int, remove, fuzzy bool) {
	if !fuzzy {
		p.PTS, p.DTS, p.Position, p.Offset = avutil.NoTimestamp, avutil.NoTimestamp, -1, 0
	}
	position := p.offset + int64(offset)
	for i := range p.times {
		t := &p.times[i]
		// The first frame can start before the first packet with known times.
		isFirst := p.Frame == 0 && p.next == 0
		if position < t.offset || !(p.Frame < t.offset || isFirst) || t.end == 0 {
			continue
		}
		if !fuzzy || t.dts != avutil.NoTimestamp {
			p.PTS, p.DTS, p.Position, p.Offset = t.pts, t.dts, t.pos, p.next-t.offset
		}
		if remove {
			t.offset = math.MaxInt64
		}
		if position < t.end {
			break
		}
	}
}

// Parse examines the next bytes of the stream.
//
// Parameters:
//   - stream: the format of the stream. The parser corrects it from the headers.
//   - data: the bytes. They are empty at the end of the stream. Then call the function again while it returns frames.
//   - pts, dts, position: the information about the packet that contains the bytes. Give avutil.NoTimestamp and -1 for the
//     second part of a packet.
//
// The result is a full frame, or an empty slice, and the number of bytes that the parser used. The frame is valid until
// the next call. It can use the memory of data.
func (p *Parser) Parse(stream *Parameters, data []byte, pts, dts, position int64) (frame []byte, used int) {
	if !p.started {
		p.next, p.offset, p.started = position, position, true
	}
	if len(data) > 0 && p.offset+int64(len(data)) != p.times[p.current].end {
		p.current = (p.current + 1) % parserTimes
		p.times[p.current] = packetTimes{p.offset, p.offset + int64(len(data)), pts, dts, position}
	}
	if p.fetch {
		p.fetch = false
		p.LastPTS, p.LastDTS, p.LastPosition = p.PTS, p.DTS, p.Position
		p.FetchTimes(0, false, false)
	}
	frame, used = p.parser.Parse(p, stream, data)
	if stream.Type == Video {
		p.fillVideo(stream)
	}
	if len(frame) > 0 {
		p.Frame, p.next, p.fetch = p.next, p.offset+int64(used), true
	}
	used = max(used, 0)
	p.offset += int64(used)
	return frame, used
}

// fillVideo gives the stream the properties that it does not have yet.
//
// Parameters:
//   - stream: the format of the stream.
func (p *Parser) fillVideo(stream *Parameters) {
	if stream.FieldOrder == FieldUnknown {
		stream.FieldOrder = p.Order
	}
	if stream.Width <= 0 && p.Width > 0 {
		stream.Width = p.Width
	}
	if stream.Height <= 0 && p.Height > 0 {
		stream.Height = p.Height
	}
	if stream.PixelFormat == avutil.PixelNone && stream.ID.Has(Enhancement) { // No decoder gives the format.
		stream.PixelFormat = p.Format
	}
}

// Combiner collects the bytes of a frame from several calls of [FrameParser]. Parsers embed it.
type Combiner struct {
	State   uint32 // The last 4 bytes that the parser examined.
	State64 uint64 // The last 8 bytes that the parser examined.
	Started bool   // The parser found the start of a frame.

	buffer       []byte // The bytes of the frame. After them come the bytes that belong to the next frame.
	carry        []byte // The start of the next frame, which came before its limit was known.
	returnedCopy bool
}

// Buffered returns the number of bytes that the combiner has for the present frame. The start of a frame that an earlier
// call already got is not part of it.
func (c *Combiner) Buffered() int {
	if c.returnedCopy {
		return 0
	}
	return len(c.buffer)
}

// Collected returns the bytes that the combiner has for the present frame. Refer to [Combiner.Buffered].
func (c *Combiner) Collected() []byte { return c.buffer[:c.Buffered()] }

// Discard removes the bytes of [Combiner.Collected]. A parser calls it when they are not a part of a frame.
func (c *Combiner) Discard() { c.buffer, c.returnedCopy = c.buffer[:0], false }

// NotFound is the value of the parameter next of [Combiner.Combine] if data does not contain the end of the frame.
const NotFound = math.MinInt32

// Combine adds data to the frame.
//
// Parameters:
//   - next: the position in data of the first byte after the frame, or [NotFound]. A negative position is in the data
//     of the calls before this one.
//   - data: the bytes. They are empty at the end of the stream.
//
// If the frame is complete, the function returns it and true. It uses the memory of data if this is possible.
func (c *Combiner) Combine(next int, data []byte) (frame []byte, complete bool) {
	c.Pending()
	if next > len(data) {
		return nil, false
	}
	if next == NotFound {
		if len(data) > 0 {
			c.buffer = append(c.buffer, data...)
			return nil, false
		}
		next = 0 // At the end of the stream, the frame contains all bytes that are left.
	}
	if next >= 0 {
		if len(c.buffer) == 0 {
			return data[:next], true
		}
		c.buffer = append(c.buffer, data[:next]...)
		c.returnedCopy = true
		return c.buffer, true
	}
	// The last bytes in the buffer belong to the next frame.
	size := max(len(c.buffer)+next, 0)
	c.carry = append(c.carry, c.buffer[size:]...)
	for _, b := range c.carry[max(len(c.carry)-4, 0):] {
		c.State = c.State<<8 | uint32(b)
	}
	c.examine(c.carry)
	c.returnedCopy = true
	return c.buffer[:size], true
}

// Split returns the next full frame, for a [FrameParser] that needs no information from the headers. It has the same results
// as [FrameParser].Parse.
//
// Parameters:
//   - p: the parser.
//   - data: the bytes. They are empty at the end of the stream.
//   - findEnd: the function that returns the position of the end of the frame, or [NotFound]. Its parameter is data.
func (c *Combiner) Split(p *Parser, data []byte, findEnd func(data []byte) int) (frame []byte, used int) {
	if p.Complete {
		return data, len(data)
	}
	next := findEnd(data)
	frame, complete := c.Combine(next, data)
	if !complete {
		return nil, len(data)
	}
	return frame, next
}

// Codes finds the start codes (0, 0, 1) in data, and also those that start in the data of the calls before this one. The
// results are the position of the last byte that the caller needs, and the 8 bytes that end there. They are also in
// State64. The caller stops the loop when it finds the end of a frame.
//
// Parameters:
//   - data: the bytes after those of the last call.
//   - extra: the number of bytes after the start code that the caller needs. It is 5 or less.
func (c *Combiner) Codes(data []byte, extra int) iter.Seq2[int, uint64] {
	const codeSize = 3
	return func(yield func(int, uint64) bool) {
		before := codeSize + extra - 1 // The distance from the start of a code to the last necessary byte.
		done := 0                      // The number of bytes that are in the state.
		for i := 0; i < len(data); i++ {
			if i >= before {
				// The rest of the codes are fully in data.
				start := bytes.Index(data[i-before:], []byte{0, 0, 1})
				if start < 0 || i+start >= len(data) {
					break
				}
				i += start
			}
			c.examine(data[done : i+1])
			done = i + 1
			if c.State64>>(8*extra)&0xFFFFFF == 1 && !yield(i, c.State64) {
				return
			}
		}
		c.examine(data[done:])
	}
}

// NextCode finds the next start code (0, 0, 1 and one more byte). It is for a parser that must also examine the bytes between
// two start codes. If that is not necessary, use [Combiner.Codes].
//
// Parameters:
//   - data: the bytes.
//   - state: the 4 bytes before data.
//
// The results are the position after the start code and the 4 bytes before that position. If there is no start code, the
// position is the end of data.
func NextCode(data []byte, state uint32) (position int, newState uint32) {
	for i := range min(3, len(data)) {
		found := state<<8 == 0x100
		if state = state<<8 | uint32(data[i]); found {
			return i + 1, state
		}
	}
	if len(data) <= 3 {
		return len(data), state
	}
	position = len(data)
	if start := bytes.Index(data[:len(data)-1], []byte{0, 0, 1}); start >= 0 {
		position = start + 4
	}
	return position, binary.BigEndian.Uint32(data[position-4:])
}

// examine adds bytes to State64.
//
// Parameters:
//   - data: the bytes. Only the last 8 bytes are important.
func (c *Combiner) examine(data []byte) {
	for _, b := range data[max(len(data)-8, 0):] {
		c.State64 = c.State64<<8 | uint64(b)
	}
}

// Carried returns the bytes at the start of the next frame that came before its limit was known.
func (c *Combiner) Carried() []byte { return c.carry }

// Pending returns the bytes at the start of the present frame that came with the calls before this one. They are valid until the
// next call of [Combiner.Combine].
func (c *Combiner) Pending() []byte {
	if c.returnedCopy {
		c.buffer, c.returnedCopy = c.buffer[:0], false
	}
	c.buffer = append(c.buffer, c.carry...)
	c.carry = c.carry[:0]
	return c.buffer
}
