// Units of LCEVC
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

// Ported to Go from libavcodec/cbs_lcevc.c, cbs_lcevc.h and cbs_lcevc_syntax_template.c in FFmpeg 9.1.

package lcevc

import (
	"fmt"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avcodec/h2645"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	cbs.Register(avcodec.LCEVC, func() cbs.Codec { return &syntax{Form: h2645.Form{Family: nal.LCEVC}} })
}

// syntax is a [cbs.Codec] for LCEVC.
type syntax struct {
	h2645.Form

	// These are the last configurations. The next blocks need them.
	global  *RawGlobalConfig
	picture *RawPictureConfig

	hasDithering bool // The state of the last picture. A picture without enhancement keeps it.
}

// Reset implements [cbs.Codec].
func (s *syntax) Reset() { s.global, s.picture = nil, nil }

// Split implements [cbs.Codec].
func (s *syntax) Split(data []byte, header bool) ([]cbs.Unit, error) {
	if !header || len(data) == 0 || data[0] == 0 {
		return s.Form.Split(data)
	}
	// This is a configuration record of MP4 (lvcC).
	const recordSize, version = 14, 1
	if len(data) < recordSize || data[0] != version {
		return nil, fmt.Errorf("the configuration record of LCEVC is not correct: %w", avutil.ErrInvalidData)
	}
	r := bitio.NewReader(data)
	r.Skip(4 * 8)
	sizeBytes := int(r.Bits(2)) + 1
	r.Skip(6 + 9*8)
	lists := int(r.Bits(8))
	return s.SplitRecord(&r, sizeBytes, func() (units int, more bool) {
		if lists--; lists < 0 {
			return 0, false
		}
		r.Skip(8) // The type of the units.
		return int(r.Bits(16)), true
	})
}

// Read implements [cbs.Codec].
func (s *syntax) Read(c *cbs.Coder, u *cbs.Unit) {
	if u.Type != nal.LCEVCSlice && u.Type != nal.LCEVCKeySlice {
		c.Stop(cbs.ErrSkip)
	}
	h := new(RawUnit)
	u.Content = h
	h.code(c, s, u.Type)
}

// Write implements [cbs.Codec].
func (s *syntax) Write(c *cbs.Coder, u *cbs.Unit) {
	h, ok := u.Content.(*RawUnit)
	if !ok {
		c.Fail("the unit is not correct for LCEVC")
	}
	h.code(c, s, u.Type)
	u.Data, u.Padding = c.Take(), 0
}

// RawUnit is a unit with a picture. The names of the elements are the same as in the specification of LCEVC.
type RawUnit struct {
	NALUnitType  int
	ReservedFlag int
	Blocks       []RawBlock
}

// code codes the unit.
//
// Parameters:
//   - c: the coder.
//   - s: the state of the stream.
//   - kind: the type of the unit.
func (h *RawUnit) code(c *cbs.Coder, s *syntax, kind int) {
	if kind == nal.LCEVCSlice {
		c.Heading("Non IDR")
	} else {
		c.Heading("IDR")
	}
	c.Fixed(1, "forbidden_zero_bit", 0)
	c.Fixed(1, "forbidden_one_bit", 1)
	c.U(5, "nal_unit_type", &h.NALUnitType)
	c.U(9, "reserved_flag", &h.ReservedFlag)
	if c.Writing() {
		for i := range h.Blocks {
			h.Blocks[i].write(c, s, h.NALUnitType)
		}
	} else {
		for more := true; more; h2645.MoreData(c, &more) {
			var b RawBlock
			b.read(c, s, h.NALUnitType)
			h.Blocks = append(h.Blocks, b)
		}
	}
	h2645.TrailingBits(c)
}

// RawBlock is a part of a unit.
type RawBlock struct {
	Type, Size int

	// Payload is a pointer to the elements of the block. It is a [*RawUnknown] if the program does not know the type.
	Payload payload

	h2645.Extension
}

// payload contains the elements of one type of block.
type payload interface {
	// code codes the elements.
	//
	// Parameters:
	//   - c: the coder. If it reads, it has only the bytes of the block.
	//   - s: the state of the stream.
	//   - unit: the type of the unit.
	code(c *cbs.Coder, s *syntax, unit int)
}

// newPayload makes the elements for a type of block.
//
// Parameters:
//   - kind: the type.
func newPayload(kind int) payload {
	switch kind {
	case SequenceConfig:
		return new(RawSequenceConfig)
	case GlobalConfig:
		return new(RawGlobalConfig)
	case PictureConfig:
		return new(RawPictureConfig)
	case EncodedData:
		return new(RawEncodedData)
	case AdditionalInfo:
		return new(RawAdditionalInfo)
	case Filler:
		return new(RawFiller)
	}
	return new(RawUnknown)
}

// These are special values for the number of bytes in a block.
const (
	sizeReserved = 6
	sizeCustom   = 7 // The number of bytes is in a different element.
)

// read reads a block.
//
// Parameters:
//   - c: the coder.
//   - s: the state of the stream.
//   - unit: the type of the unit.
func (b *RawBlock) read(c *cbs.Coder, s *syntax, unit int) {
	c.Heading("Process Block")
	c.U(3, "payload_size_type", &b.Size)
	c.U(5, "payload_type", &b.Type)
	switch b.Size {
	case sizeReserved:
		c.Fail("the size of the block has a reserved value")
	case sizeCustom:
		codeMultiByte(c, "custom_byte_size", &b.Size)
	}
	if b.Size > c.Left()/8 {
		c.Fail("the block has %d bytes, but the unit is shorter", b.Size)
	}
	b.Payload = newPayload(b.Type)
	c.Within(b.Size, func() { b.codeContents(c, s, unit) })
}

// write writes a block.
//
// Parameters:
//   - c: the coder.
//   - s: the state of the stream.
//   - unit: the type of the unit.
func (b *RawBlock) write(c *cbs.Coder, s *syntax, unit int) {
	contents := cbs.NewWriter()
	b.codeContents(contents, s, unit)
	data := contents.Take()
	b.Size = len(data)
	sizeType := min(b.Size, sizeCustom)
	if sizeType == sizeReserved {
		sizeType = sizeCustom
	}
	c.U(3, "payload_size_type", &sizeType)
	c.U(5, "payload_type", &b.Type)
	if sizeType == sizeCustom {
		codeMultiByte(c, "custom_byte_size", &b.Size)
	}
	c.WriteBytes(data)
}

// codeContents codes the elements of a block and the bits after them.
//
// Parameters:
//   - c: the coder. If it reads, it has only the bytes of the block.
//   - s: the state of the stream.
//   - unit: the type of the unit.
func (b *RawBlock) codeContents(c *cbs.Coder, s *syntax, unit int) {
	start := c.Position()
	b.Payload.code(c, s, unit)
	if _, ok := b.Payload.(*RawUnknown); ok {
		return
	}
	if c.Aligned() && b.Bits == 0 && c.Position()-start >= 8*b.Size {
		return
	}
	if c.Reading() {
		// An early version of the specification had no end marker. Then the last byte is zero.
		r := c.Peek()
		last := min(r.Left(), 8)
		r.Skip(r.Left() - last)
		if r.Bits(last) == 0 {
			return
		}
	}
	b.Extension.Code(c, "payload_bit_equal_to_one", "payload_bit_equal_to_zero")
}

// codeMultiByte codes a number with 7 bits in each byte. The high bit of a byte tells if there are more bytes.
//
// Parameters:
//   - c: the coder.
//   - name: the name of the element.
//   - v: the number.
func codeMultiByte(c *cbs.Coder, name string, v *int) {
	const mostBytes, size, more = 10, 7, 0x80
	if c.Writing() {
		c.Check(name, *v, 0, math.MaxUint32)
		for i := (max(bits.Len(uint(*v)), 1) - 1) / size; i >= 0; i-- {
			b := uint32(*v>>(size*i)) & (more - 1)
			if i > 0 {
				b |= more
			}
			c.WriteBits(8, b)
		}
		return
	}
	start, value := c.Peek(), uint64(0)
	for range mostBytes {
		b := c.ReadBits(8, name)
		value = value<<size | uint64(b&(more-1))
		if b&more == 0 {
			break
		}
	}
	if value > math.MaxUint32 {
		c.Fail("%s is larger than 32 bits", name)
	}
	*v = int(value)
	c.Trace(start, name, *v)
}

// RawUnknown contains the bytes of a block with an unknown type.
type RawUnknown struct{ Data []byte }

func (h *RawUnknown) code(c *cbs.Coder, _ *syntax, _ int) { codeRest(c, "payload_byte", &h.Data) }

// codeRest codes all bytes that remain.
//
// Parameters:
//   - c: the coder.
//   - name: the name of the bytes.
//   - data: the bytes.
func codeRest(c *cbs.Coder, name string, data *[]byte) {
	if c.Reading() {
		*data = make([]byte, c.Left()/8)
	}
	c.Bytes(name, *data, 0)
}

// RawFiller contains bytes without a function.
type RawFiller struct{ Size int }

func (h *RawFiller) code(c *cbs.Coder, _ *syntax, _ int) {
	c.Heading("Filler")
	if c.Reading() {
		h.Size = c.Left() / 8
	}
	for range h.Size {
		c.Fixed(8, "filler_byte", 0xAA)
	}
}
