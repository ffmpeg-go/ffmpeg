// Coded headers that H.264, HEVC and VVC have in common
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

// Ported to Go from libavcodec/cbs_h2645.c and libavcodec/h2645_parse.c in FFmpeg 9.1.

// Package h2645 contains the parts of the syntax that H.264, HEVC and VVC have in common: the list of units in a packet, the
// messages, and the information about the colors. The packages of the codecs use it to make a [cbs.Codec].
package h2645

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math/bits"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// Form is the form of the packets of a stream. A codec has it as a part, and gets the method Join of [cbs.Codec] from it.
//
// The data of a unit in a [cbs.Unit] do not have the bytes that prevent an incorrect start code.
type Form struct {
	Family nal.Family

	sizeBytes int // The number of bytes in the size before each unit. It is 0 if the stream has start codes.
}

// Split finds the units of a packet.
//
// Parameters:
//   - data: the packet.
func (f *Form) Split(data []byte) ([]cbs.Unit, error) { return f.split(nil, data, f.sizeBytes) }

// SplitRecord finds the units in a configuration record of an MP4 file. All packets after it have sizes before the units.
//
// Parameters:
//   - r: the lists of units in the record. A list is a number of units, and the size and the data of each unit.
//   - sizeBytes: the number of bytes in the size before each unit of a packet.
//   - count: reads the number of units in the next list. The result more is false at the end of the record.
func (f *Form) SplitRecord(r *bitio.Reader, sizeBytes int, count func() (units int, more bool)) (units []cbs.Unit, err error) {
	f.sizeBytes = sizeBytes
	for {
		remaining, more := count()
		if !more {
			return units, nil
		}
		list := r.Rest()
		for range remaining {
			r.Skip(int(r.Bits(16)) * 8)
		}
		if r.Left() < 0 {
			return nil, fmt.Errorf("the configuration record is too short: %w", avutil.ErrInvalidData)
		}
		if units, err = f.split(units, list[:len(list)-len(r.Rest())], 2); err != nil {
			return nil, err
		}
	}
}

// split adds the units of data to a list.
//
// Parameters:
//   - units: the list.
//   - data, sizeBytes: refer to [SplitRaw].
func (f *Form) split(units []cbs.Unit, data []byte, sizeBytes int) ([]cbs.Unit, error) {
	list, err := SplitRaw(data, sizeBytes)
	for _, unit := range list {
		units = f.add(units, unit)
	}
	return units, err
}

// SplitRaw finds the units of data in the form that the stream has. The units contain the bytes that prevent an incorrect start code.
//
// Parameters:
//   - data: the data.
//   - sizeBytes: the number of bytes in the size before each unit, or 0 for start codes.
func SplitRaw(data []byte, sizeBytes int) (units [][]byte, err error) {
	const smallest = 4 // There is no unit in shorter data.
	if sizeBytes == 0 {
		if start := bytes.Index(data, startCode); start < 0 && len(data) >= smallest {
			return nil, fmt.Errorf("the packet has no start code: %w", avutil.ErrInvalidData)
		}
		return slices.Collect(nal.RawUnits(data)), nil
	}
	for len(data) >= smallest {
		var number [4]byte
		copy(number[4-sizeBytes:], data)
		size := int(binary.BigEndian.Uint32(number[:]))
		if data = data[sizeBytes:]; size <= 0 || size > len(data) {
			return nil, fmt.Errorf("the size of a unit is %d, but the packet has %d bytes: %w", size, len(data), avutil.ErrInvalidData)
		}
		unit := data[:size]
		data = data[size:]
		// Some incorrect streams have more units after a start code.
		if start := bytes.Index(unit, startCode); start >= 0 {
			units = append(units, unit[:start])
			units = slices.AppendSeq(units, nal.RawUnits(unit[start:]))
			continue
		}
		units = append(units, unit)
	}
	return units, nil
}

// startCode is the marker before a unit.
var startCode = []byte{0, 0, 1}

// add adds a unit to a list, if the program can use it.
//
// Parameters:
//   - units: the list.
//   - raw: the unit in the form that the stream has.
func (f *Form) add(units []cbs.Unit, raw []byte) []cbs.Unit {
	data := raw
	if bytes.Contains(raw, []byte{0, 0, 3}) {
		data = nal.Payload(raw, 0)
	}
	data = bytes.TrimRight(data, "\x00")
	kind, ok := f.Family.Type(data)
	if !ok {
		return units
	}
	if f.Family == nal.HEVC && !f.Family.IsParameterSet(kind) {
		// The program does not read the pictures of the other layers.
		if layer := data[0]&1<<5 | data[1]>>3; layer > 0 {
			return units
		}
	}
	return append(units, cbs.Unit{Type: int(kind), Data: data})
}

// Join implements [cbs.Codec]. The result always has start codes.
func (f *Form) Join(units []cbs.Unit) ([]byte, error) {
	size := 0
	for _, u := range units {
		size += 4 + len(u.Data)
	}
	data := make([]byte, 0, size+size/64) // Most units have few bytes that prevent an incorrect start code.
	for i, u := range units {
		data = nal.AppendPayload(f.Family.AppendStartCode(data, byte(u.Type), i == 0), u.Data)
	}
	return data, nil
}

// TrailingBits codes the end of a unit: a one, and zeros until the start of a byte.
//
// Parameters:
//   - c: the coder.
func TrailingBits(c *cbs.Coder) { EndMarker(c, "rbsp_stop_one_bit", "rbsp_alignment_zero_bit") }

// EndMarker codes a one, and zeros until the start of a byte.
//
// Parameters:
//   - c: the coder.
//   - one, zero: the names of the elements.
func EndMarker(c *cbs.Coder, one, zero string) {
	c.Fixed(1, one, 1)
	for !c.Aligned() {
		c.Fixed(1, zero, 0)
	}
}

// MoreData finds if a unit has more elements before its trailing bits.
//
// Parameters:
//   - c: the coder.
//   - more: the result. If the coder writes, the function does not change it.
func MoreData(c *cbs.Coder, more *bool) bool {
	if c.Reading() {
		*more = hasMore(c)
	}
	return *more
}

// hasMore is [MoreData] for a coder that reads.
//
// Parameters:
//   - c: the coder.
func hasMore(c *cbs.Coder) bool { return c.Left() > 8 || beforeMarker(c) > 0 }

// HasExtension tells if a message has more bits after the elements that the program read.
//
// Parameters:
//   - c: a coder that reads the message.
func HasExtension(c *cbs.Coder) bool {
	left := c.Left()
	if left <= 0 || left > 7 {
		return left > 7
	}
	// The first bit is the end marker if all other bits are zeros.
	r := c.Peek()
	return r.Peek(left)&(1<<uint(left-1)-1) != 0
}

// beforeMarker returns the number of bits before the end marker, which is the last one in the data. If the last byte has no
// marker, the result is negative.
//
// Parameters:
//   - c: a coder that reads.
func beforeMarker(c *cbs.Coder) int {
	left := c.Left()
	size := min(left, 8)
	r := c.Peek()
	r.Skip(left - size)
	last := r.Peek(size)
	if last == 0 {
		return -1
	}
	return left - bits.TrailingZeros32(last) - 1
}

// FillerData codes the bytes of a unit that only makes the stream longer.
//
// Parameters:
//   - c: the coder.
//   - size: the number of bytes.
func FillerData(c *cbs.Coder, size *int) {
	const filler = 0xff
	if c.Reading() {
		for r := c.Peek(); r.Peek(8) == filler; r.Skip(8) {
			*size++
		}
	}
	for range *size {
		c.Fixed(8, "ff_byte", filler)
	}
}

// ExtensionData contains the bits at the end of a unit that the program does not know.
type ExtensionData struct {
	Data      []byte
	BitLength int
}

// Code codes the bits.
//
// Parameters:
//   - c: the coder.
func (e *ExtensionData) Code(c *cbs.Coder) {
	if c.Reading() {
		if e.BitLength = beforeMarker(c); e.BitLength <= 0 {
			e.BitLength = 0
			return
		}
		e.Data = make([]byte, (e.BitLength+7)/8)
	}
	for i := range e.BitLength {
		shift := 7 - i%8
		bit := int(e.Data[i/8] >> shift & 1)
		c.U(1, "extension_data", &bit)
		e.Data[i/8] |= byte(bit << shift)
	}
}

// SliceData contains the data of a slice after its header.
type SliceData struct {
	Data     []byte // It includes the trailing bits. It is nil if the unit has only a header.
	BitStart int    // The number of bits in the first byte that are a part of the header.
}

// Code codes the data.
//
// Parameters:
//   - c: the coder.
//   - unit: the data of the unit, if the coder reads. The result uses the same memory.
func (s *SliceData) Code(c *cbs.Coder, unit []byte) {
	if c.Reading() && !hasMore(c) {
		c.Fail("the slice has no data")
	}
	s.CodeAny(c, unit)
}

// CodeAny is the same as [SliceData.Code], but the data can contain only zeros.
//
// Parameters:
//   - c, unit: refer to [SliceData.Code].
func (s *SliceData) CodeAny(c *cbs.Coder, unit []byte) {
	switch {
	case c.Reading():
		if c.Left() == 0 {
			c.Fail("the slice has no data")
		}
		position := c.Position()
		s.Data, s.BitStart = unit[position/8:], position%8
	case len(s.Data) > 0:
		s.write(c)
	}
}

// write writes the data.
//
// Parameters:
//   - c: the coder.
func (s *SliceData) write(c *cbs.Coder) {
	rest := s.Data
	if s.BitStart > 0 {
		size := 8 - s.BitStart
		first := uint32(rest[0]) & (1<<uint(size) - 1)
		if rest = rest[1:]; len(rest) == 0 {
			s.writeEnd(c, size, first)
			return
		}
		c.WriteBits(size, first)
	}
	if c.Aligned() {
		c.WriteBytes(rest)
		return
	}
	for ; len(rest) > 4; rest = rest[4:] {
		c.WriteBits(32, binary.BigEndian.Uint32(rest))
	}
	for ; len(rest) > 1; rest = rest[1:] {
		c.WriteBits(8, uint32(rest[0]))
	}
	s.writeEnd(c, 8, uint32(rest[0]))
}

// writeEnd writes the bits up to the last one, and zeros until the start of a byte.
//
// Parameters:
//   - c: the coder.
//   - size: the number of bits.
//   - v: the bits.
func (s *SliceData) writeEnd(c *cbs.Coder, size int, v uint32) {
	zeros := min(bits.TrailingZeros32(v), size)
	c.WriteBits(size-zeros, v>>uint(zeros))
	c.WriteBits(-c.Position()&7, 0)
}
