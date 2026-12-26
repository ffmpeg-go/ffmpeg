// Header of JPEG XL files
// Copyright (c) 2021-2023 Leo Izen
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

// Ported to Go from libavcodec/jpegxl_parse.c in FFmpeg 9.1.

// Package jpegxl reads the headers of JPEG XL pictures.
package jpegxl

import (
	"encoding/binary"
	"errors"
	"math"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are the first bytes of a picture. The codestream can be alone or in a container with boxes.
const (
	Codestream = "\xff\x0a"
	Container  = "\x00\x00\x00\x0cJXL "
)

// These are the levels of the tests for [Parse]. The higher number permits more features of the format.
const (
	NoTests = 0
	Level5  = 5
	Level10 = 10
)

// ErrShort tells that the header is not complete.
var ErrShort = errors.New("the JPEG XL header is not complete")

// These are the numbers of some properties in the header.
const (
	extraAlpha = 0
	extraSpot  = 2
	extraBlack = 4
	extraCFA   = 5

	SpaceRGB  = 0
	SpaceGray = 1
	SpaceXYB  = 2

	WhiteD65    = 1
	whiteCustom = 2
	WhiteDCI    = 11

	PrimariesSRGB   = 1
	primariesCustom = 2
	Primaries2100   = 9
	PrimariesP3     = 11

	TransferBT709  = 1
	TransferLinear = 8
	TransferSRGB   = 13
	TransferPQ     = 16
	TransferDCI    = 17
	TransferHLG    = 18
	NamedCurve     = 1 << 24 // The transfer characteristic is a number of a curve, not a gamma value.

	largestEnum = 63
)

// Header describes a picture.
type Header struct {
	Width, Height           int // The size after the rotation.
	CodedWidth, CodedHeight int
	BitDepth                int
	HasAlpha, Associated    bool // The picture has an alpha channel, and the colors are multiplied by it.

	Animated     bool
	TimeBase     avutil.Rational // Only for an animation.
	HasTimecodes bool

	Space, White, Primaries int
	Transfer                int // A gamma value or, with the bit [NamedCurve], a number of a curve.

	IsXYB, HasICC bool
	ExtraChannels int

	Bits int // The size of the header in bits.
}

// parser reads a header.
type parser struct {
	bits  bitio.LittleReader
	level int
}

// number is one of the four forms of an integer: a constant, and more bits that the header contains.
type number struct {
	constant uint32
	bits     int
}

// These are the forms of some integers.
var (
	enumForms   = [4]number{{0, 0}, {1, 0}, {2, 4}, {18, 6}}
	sizeForms   = [4]number{{1, 9}, {1, 13}, {1, 18}, {1, 30}}
	colorForms  = [4]number{{0, 19}, {524288, 19}, {1048576, 20}, {2097152, 21}}
	blockForms  = [4]number{{16, 0}, {32, 0}, {1, 5}, {33, 9}}
	pixelForms  = [4]number{{1, 6}, {65, 8}, {321, 10}, {1345, 12}}
	floatForms  = [4]number{{32, 0}, {16, 0}, {24, 0}, {1, 6}}
	depthForms  = [4]number{{8, 0}, {10, 0}, {12, 0}, {1, 6}}
	nameForms   = [4]number{{0, 0}, {0, 4}, {16, 5}, {48, 10}}
	shiftForms  = [4]number{{0, 0}, {3, 0}, {4, 0}, {1, 3}}
	filterForms = [4]number{{1, 0}, {0, 2}, {3, 4}, {19, 8}}
	extraForms  = [4]number{{0, 0}, {1, 0}, {2, 4}, {1, 12}}
	rateForms   = [4]number{{100, 0}, {1000, 0}, {1, 10}, {1, 30}}
	unitForms   = [4]number{{1, 0}, {1001, 0}, {1, 8}, {1, 10}}
	loopForms   = [4]number{{0, 0}, {0, 3}, {0, 16}, {0, 32}}
)

// integer reads an integer.
//
// Parameters:
//   - forms: the four forms.
func (p *parser) integer(forms *[4]number) uint32 {
	f := forms[p.bits.Bits(2)]
	return f.constant + uint32(p.bits.Bits64(f.bits))
}

// enum reads the number of a property.
func (p *parser) enum() (int, error) {
	n := int(p.integer(&enumForms))
	if p.level != NoTests && n > largestEnum {
		return 0, avutil.ErrInvalidData
	}
	return n, nil
}

// long reads an integer of up to 64 bits.
func (p *parser) long() uint64 {
	switch p.bits.Bits(2) {
	case 1:
		return 1 + uint64(p.bits.Bits(4))
	case 2:
		return 17 + uint64(p.bits.Bits(8))
	case 3:
		v := uint64(p.bits.Bits(12))
		for shift := 12; p.bits.Flag(); shift += 8 {
			if shift >= 60 {
				return v | uint64(p.bits.Bits(4))<<shift
			}
			v |= uint64(p.bits.Bits(8)) << shift
		}
		return v
	}
	return 0
}

// width reads the width of a picture. It is frequently a ratio of the height.
//
// Parameters:
//   - height: the height.
//   - read: reads the width if it is not a ratio.
func (p *parser) width(height uint32, read func() uint32) uint32 {
	ratios := [8]struct{ num, den uint64 }{{}, {1, 1}, {12, 10}, {4, 3}, {3, 2}, {16, 9}, {5, 4}, {2, 1}}
	if r := ratios[p.bits.Bits(3)]; r.num != 0 {
		if w := uint32(uint64(height) * r.num / r.den); w != 0 {
			return w
		}
	}
	return read()
}

// size reads the size of the picture.
//
// Parameters:
//   - level: the level of the tests.
func (p *parser) size(level int) (width, height uint32, err error) {
	read := func() uint32 { return p.integer(&sizeForms) }
	if p.bits.Flag() {
		read = func() uint32 { return (p.bits.Bits(5) + 1) << 3 }
	}
	height = read()
	width = p.width(height, read)
	const most = 1 << 18
	if level != NoTests && (width > most || height > most || (width>>4)*(height>>4) > 1<<20) {
		err = avutil.ErrInvalidData
	}
	return width, height, err
}

// skipPreview reads the size of the preview.
func (p *parser) skipPreview() {
	read := func() uint32 { return p.integer(&pixelForms) }
	if p.bits.Flag() {
		read = func() uint32 { return p.integer(&blockForms) << 3 }
	}
	p.width(read(), read)
}

// depth reads the number of bits of a sample.
func (p *parser) depth() int {
	if !p.bits.Flag() {
		return int(p.integer(&depthForms))
	}
	depth := p.integer(&floatForms)
	p.bits.Skip(4) // The size of the exponent.
	return int(depth)
}

// extraChannel reads the description of a channel that is not a color.
//
// Parameters:
//   - h: gets the properties of the alpha channel.
func (p *parser) extraChannel(h *Header) error {
	if p.bits.Flag() {
		h.HasAlpha, h.Associated = true, false
		return nil
	}
	kind, err := p.enum()
	if err != nil || p.level != NoTests && p.level < Level10 && kind == extraBlack {
		return avutil.ErrInvalidData
	}
	p.depth()
	p.integer(&shiftForms)
	nameSize := 8 * int(p.integer(&nameForms))
	if p.bits.Left() < nameSize {
		return ErrShort
	}
	p.bits.Skip(nameSize)
	switch kind {
	case extraAlpha:
		h.HasAlpha, h.Associated = true, p.bits.Flag()
	case extraSpot:
		p.bits.Skip(4 * 16)
	case extraCFA:
		p.integer(&filterForms)
	}
	return nil
}

// extraFields reads the fields that only some pictures have.
//
// Parameters:
//   - h: gets the properties.
func (p *parser) extraFields(h *Header) {
	if p.bits.Bits(3) > 3 {
		h.Width, h.Height = h.Height, h.Width // The orientation.
	}
	if p.bits.Flag() {
		p.size(NoTests) // The size for the screen.
	}
	if p.bits.Flag() {
		p.skipPreview()
	}
	if p.bits.Flag() {
		h.Animated = true
		h.TimeBase.Den = int(int32(p.integer(&rateForms)))
		h.TimeBase.Num = int(int32(p.integer(&unitForms)))
		p.integer(&loopForms)
		h.HasTimecodes = p.bits.Flag()
	}
}

// colors reads the description of the colors.
//
// Parameters:
//   - h: gets the properties.
func (p *parser) colors(h *Header) (err error) {
	h.HasICC = p.bits.Flag()
	if h.Space, err = p.enum(); err != nil || h.HasICC {
		return err
	}
	if h.Space != SpaceXYB {
		if h.White, err = p.enum(); err != nil {
			return err
		}
		if h.White == whiteCustom {
			p.integer(&colorForms)
			p.integer(&colorForms)
		}
		if h.Space != SpaceGray {
			if h.Primaries, err = p.enum(); err != nil {
				return err
			}
			if h.Primaries == primariesCustom {
				for range 6 {
					p.integer(&colorForms)
				}
				if p.bits.Left() <= 0 {
					return ErrShort
				}
			}
		}
	}
	if p.bits.Flag() {
		h.Transfer = int(p.bits.Bits(24))
	} else if h.Transfer, err = p.enum(); err != nil {
		return err
	} else {
		h.Transfer |= NamedCurve
	}
	_, err = p.enum() // The rendering intent.
	return err
}

// skipExtensions ignores the extensions of the header.
func (p *parser) skipExtensions() error {
	extensions, size := p.long(), uint64(0)
	if p.bits.Left() <= 0 {
		return ErrShort
	}
	if extensions == 0 {
		return nil
	}
	for i := range 64 {
		if extensions>>i&1 != 0 {
			size += p.long()
		}
		if p.bits.Left() <= 0 {
			return ErrShort
		}
	}
	if size > math.MaxInt32 || uint64(p.bits.Left()) <= size {
		return ErrShort
	}
	p.bits.Skip(int(size))
	return nil
}

// properties reads the format of the samples.
//
// Parameters:
//   - h: gets the properties.
//   - extra: true if the header has the fields that only some pictures have.
func (p *parser) properties(h *Header, extra bool) error {
	h.BitDepth = p.depth()
	limited := p.level != NoTests && p.level < Level10
	if smallBuffers := p.bits.Flag(); !smallBuffers && limited {
		return avutil.ErrInvalidData
	}
	if h.ExtraChannels = int(p.integer(&extraForms)); h.ExtraChannels > 4 && limited {
		return avutil.ErrInvalidData
	}
	for range h.ExtraChannels {
		if err := p.extraChannel(h); err != nil {
			return err
		}
		if p.bits.Left() <= 0 {
			return ErrShort
		}
	}
	h.IsXYB = p.bits.Flag()
	if usual := p.bits.Flag(); !usual {
		if err := p.colors(h); err != nil {
			return err
		}
	}
	if extra && !p.bits.Flag() {
		p.bits.Skip(16 + 16 + 1 + 16) // The tone mapping.
	}
	return p.skipExtensions()
}

// Parse reads the header of a codestream.
//
// Parameters:
//   - data: the start of the codestream.
//   - level: the level of the tests, such as [Level5].
func Parse(data []byte, level int) (*Header, error) {
	p := &parser{bitio.NewLittleReader(data), level}
	h := &Header{IsXYB: true, White: WhiteD65, Primaries: PrimariesSRGB, Transfer: NamedCurve | TransferSRGB}
	if signature := p.bits.Bits(16); level != NoTests && (byte(signature) != Codestream[0] || byte(signature>>8) != Codestream[1]) {
		return nil, avutil.ErrInvalidData
	}
	width, height, err := p.size(level)
	if err != nil {
		return nil, err
	}
	h.CodedWidth, h.CodedHeight = int(width), int(height)
	h.Width, h.Height = h.CodedWidth, h.CodedHeight

	usual, extra := p.bits.Flag(), false
	if !usual {
		if extra = p.bits.Flag(); extra {
			p.extraFields(h)
		}
	}
	if p.bits.Left() <= 0 {
		return nil, ErrShort
	}
	if !usual {
		if err := p.properties(h, extra); err != nil {
			return nil, err
		}
	}
	if h.BitDepth == 0 {
		h.BitDepth = 8
	}

	if usualTransform := p.bits.Flag(); !usualTransform {
		if h.IsXYB && !p.bits.Flag() {
			p.bits.Skip(16 * 16)
		}
		for _, weights := range []int{15, 55, 210} {
			if p.bits.Flag() {
				p.bits.Skip(16 * weights)
			}
		}
	}
	if left := -p.bits.Position() & 7; !h.HasICC && left != 0 && p.bits.Bits(left) != 0 {
		return nil, avutil.ErrInvalidData
	}
	if p.bits.Left() < 0 {
		return nil, ErrShort
	}
	h.Bits = p.bits.Position()
	return h, nil
}

// Collector copies the start of the codestream from the boxes of a container.
type Collector struct {
	Most   int    // The largest number of bytes to copy.
	Stream []byte // The bytes. Each call of Collect adds some.
}

// Collect copies bytes from the boxes until it has the largest number of bytes or the full codestream.
//
// Parameters:
//   - data: the container, from the start of a box.
//
// The result is the size of the boxes. It can be larger than data. If data ends in the header of a box, the error is
// [ErrShort].
func (c *Collector) Collect(data []byte) (size int, err error) {
	big := binary.BigEndian
	for isLast := false; ; {
		if len(data) < 8 {
			return 0, ErrShort
		}
		contentSize, tag, headerSize := uint64(big.Uint32(data)), string(data[4:8]), uint64(8)
		if data = data[8:]; contentSize == 1 {
			if len(data) < 8 {
				return 0, ErrShort
			}
			contentSize, headerSize = big.Uint64(data), 16
			data = data[8:]
		}
		isEndless := contentSize == 0 // The box continues to the end of the file.
		if !isEndless {
			if contentSize <= headerSize {
				return 0, avutil.ErrInvalidData
			}
			contentSize -= headerSize
		}
		if tag == "jxlp" { // One of several parts, with its number.
			if len(data) < 4 {
				return 0, ErrShort
			}
			isLast = data[0]&0x80 != 0
			data = data[4:]
			if !isEndless {
				if contentSize <= 4 {
					return 0, avutil.ErrInvalidData
				}
				contentSize -= 4
			}
		}
		isLast = isLast || tag == "jxlc"
		if isEndless {
			contentSize = uint64(len(data))
		} else {
			// As in FFmpeg, the size does not include the number of a part.
			size = int(min(uint64(size)+contentSize+headerSize, math.MaxInt32))
		}
		contents := data[:min(contentSize, uint64(len(data)))]
		if tag == "jxlc" || tag == "jxlp" {
			contents = contents[:min(len(contents), c.Most-len(c.Stream))]
			c.Stream = append(c.Stream, contents...)
		}
		data = data[len(contents):]
		if isLast || len(data) == 0 || len(c.Stream) >= c.Most {
			return size, nil
		}
	}
}
