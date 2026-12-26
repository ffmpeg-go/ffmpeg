// Frame headers of JPEG XL pictures
// Copyright (c) 2023 Leo Izen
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

// Ported to Go from libavcodec/jpegxl_parser.c in FFmpeg 9.1.

package jpegxl

import (
	"errors"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are the types of the frames.
const (
	frameRegular = iota
	frameLow     // The low frequencies of a different frame.
	frameReference
	frameSkipProgressive
)

// These are the operations between a frame and the picture before it.
const (
	blendReplace = iota
	blendAdd
	blendAlpha
	blendMultiplyAdd
	blendMultiply
)

const flagUseLow = 32 // The frame uses the low frequencies of a different frame.

// These are the forms of some integers.
var (
	scaleForms     = [4]number{{1, 0}, {2, 0}, {4, 0}, {8, 0}}
	passForms      = [4]number{{1, 0}, {2, 0}, {3, 0}, {4, 3}}
	reductionForms = [4]number{{0, 0}, {1, 0}, {2, 0}, {3, 1}}
	lastPassForms  = [4]number{{0, 0}, {1, 0}, {2, 0}, {0, 3}}
	cropForms      = [4]number{{0, 8}, {256, 11}, {2304, 14}, {18688, 30}}
	blendForms     = [4]number{{0, 0}, {1, 0}, {2, 0}, {3, 2}}
	durationForms  = [4]number{{0, 0}, {1, 0}, {0, 8}, {0, 32}}
	sectionForms   = [4]number{{0, 10}, {1024, 14}, {17408, 22}, {4211712, 30}}
)

// Frame describes a frame.
type Frame struct {
	IsLast   bool
	Bits     uint32 // The size of the frame with its header, in bits.
	BodyBits uint32 // The size without the header.
}

// align goes to the start of the next byte.
func (p *parser) align() { p.bits.Skip(-p.bits.Position() & 7) }

// SkipICC reads the compressed ICC profile and returns the position after it in bits.
//
// Parameters:
//   - data: the codestream.
//   - position: the position of the profile in bits.
func SkipICC(data []byte, position int) (int, error) {
	p := &parser{bits: bitio.NewLittleReader(data)}
	p.bits.Skip(position)
	const (
		contexts     = 41
		smallestSize = 132 // The size of the header of a profile.
	)
	size := p.long()
	if size == 0 || size > 1<<22 {
		return 0, avutil.ErrInvalidData
	}
	d, err := newEntropyDecoder(p, contexts)
	if err != nil {
		return 0, err
	}
	// The first bytes are the size of the profile.
	var last, last2 uint32
	profileSize, shift, hasSize := uint64(0), 0, false
	for i := range size {
		b, err := d.next(iccContext(i, last, last2))
		if err != nil {
			return 0, err
		}
		if b > 255 {
			return 0, avutil.ErrInvalidData
		}
		if err := p.check(); err != nil {
			return 0, err
		}
		last, last2 = b, last
		if !hasSize {
			profileSize += uint64(b&0x7F) << shift
			if shift += 7; b&0x80 == 0 {
				hasSize = true
			} else if shift > 56 {
				return 0, avutil.ErrInvalidData
			}
		} else if profileSize < smallestSize {
			return 0, avutil.ErrInvalidData
		}
	}
	p.align()
	return p.bits.Position(), nil
}

// iccContext returns the context for a byte of the ICC profile.
//
// Parameters:
//   - i: the position of the byte.
//   - last, last2: the two bytes before it.
func iccContext(i uint64, last, last2 uint32) int {
	if i <= 128 {
		return 0
	}
	// class returns 0 for a letter, 1 for a digit and -1 for all other bytes.
	class := func(b uint32) int {
		switch {
		case b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z':
			return 0
		case b >= '0' && b <= '9' || b == '.' || b == ',':
			return 1
		}
		return -1
	}
	a, b := class(last), class(last2)
	if a < 0 {
		switch {
		case last <= 1:
			a = int(last) + 2
		case last < 16:
			a = 4
		case last > 240 && last < 255:
			a = 5
		case last == 255:
			a = 6
		default:
			a = 7
		}
	}
	if b < 0 {
		switch {
		case last2 < 16:
			b = 2
		case last2 > 240:
			b = 3
		default:
			b = 4
		}
	}
	return 1 + a + b*8
}

// signed changes a number to one with a sign. The lowest bit is the sign. As in FFmpeg, a negative number becomes a large
// positive one. Then the parser does not use the frame as a full picture.
//
// Parameters:
//   - v: the number.
func signed(v uint32) int32 {
	if v&1 != 0 {
		return int32((-v - 1) / 2)
	}
	return int32(v / 2)
}

// divideUp divides a number and returns the next larger integer.
//
// Parameters:
//   - v, by: the numbers.
func divideUp(v, by uint32) uint32 { return (v-1)/by + 1 }

// ParseFrame reads the header of a frame.
//
// Parameters:
//   - data: the codestream.
//   - position: the position of the frame in bits.
//   - h: the header of the picture.
func ParseFrame(data []byte, position int, h *Header) (*Frame, error) {
	p := &parser{bits: bitio.NewLittleReader(data)}
	p.bits.Skip(position)
	f := &Frame{IsLast: true}
	width, height := uint32(h.CodedWidth), uint32(h.CodedHeight)
	scale, lowLevel, passes, groupShift := uint32(1), 0, uint32(1), 1
	if usual := p.bits.Flag(); !usual {
		kind, isModular := p.bits.Bits(2), p.bits.Flag()
		flags := p.long()
		hasYCbCr := !h.IsXYB && p.bits.Flag()
		if flags&flagUseLow == 0 {
			if hasYCbCr {
				p.bits.Skip(6)
			}
			scale = p.integer(&scaleForms)
			p.bits.Skip(2 * h.ExtraChannels)
			if err := p.check(); err != nil {
				return nil, err
			}
		}
		if isModular {
			groupShift = int(p.bits.Bits(2))
		} else if h.IsXYB {
			p.bits.Skip(6)
		}
		if kind != frameReference {
			passes = p.passes()
		}
		hasCrop, isFull := false, true
		if kind == frameLow {
			lowLevel = 1 + int(p.bits.Bits(2))
		} else {
			hasCrop = p.bits.Flag()
		}
		if hasCrop {
			var x, y int32
			if kind != frameReference {
				x, y = signed(p.integer(&cropForms)), signed(p.integer(&cropForms))
			}
			width, height = p.integer(&cropForms), p.integer(&cropForms)
			isFull = x <= 0 && y <= 0 && width+uint32(x) >= uint32(h.CodedWidth) && height+uint32(y) >= uint32(h.CodedHeight)
		}
		if err := p.check(); err != nil {
			return nil, err
		}
		if err := p.blending(f, h, int(kind), isFull); err != nil {
			return nil, err
		}
		if err := p.filters(isModular); err != nil {
			return nil, err
		}
	}

	width = divideUp(divideUp(width, scale), 1<<(3*lowLevel))
	height = divideUp(divideUp(height, scale), 1<<(3*lowLevel))
	groupSize := uint32(128) << groupShift
	groups := divideUp(width, groupSize) * divideUp(height, groupSize)
	largeGroups := divideUp(width, groupSize<<3) * divideUp(height, groupSize<<3)
	sections := uint32(1)
	if groups != 1 || passes != 1 {
		sections = 2 + largeGroups + groups*passes
	}
	const smallestEntry = 12
	if int64(sections)*smallestEntry > int64(p.bits.Left()) {
		return nil, ErrShort
	}
	if isPermuted := p.bits.Flag(); isPermuted {
		if width > uint32(h.CodedWidth)*8 || height > uint32(h.CodedHeight)*8 {
			return nil, errLarge
		}
		if err := p.skipPermutation(sections); err != nil {
			return nil, err
		}
	}
	p.align()
	for range sections {
		f.BodyBits += 8 * p.integer(&sectionForms)
		if err := p.check(); err != nil {
			return nil, err
		}
	}
	p.align()
	f.Bits = f.BodyBits + uint32(p.bits.Position()-position)
	return f, nil
}

// errLarge tells that a frame is much larger than the picture.
var errLarge = errors.New("the size of the JPEG XL frame exceeds the maximum size")

// passes reads the number of passes of a frame.
func (p *parser) passes() uint32 {
	passes := p.integer(&passForms)
	if passes != 1 {
		reductions := p.integer(&reductionForms)
		p.bits.Skip(2 * int(passes-1))
		p.bits.Skip(2 * int(reductions))
		for range reductions {
			p.integer(&lastPassForms)
		}
	}
	return passes
}

// blending reads the operations with the picture before the frame, and the name of the frame.
//
// Parameters:
//   - f: gets the property IsLast.
//   - h: the header of the picture.
//   - kind: the type of the frame.
//   - isFull: true if the frame has all pixels of the picture.
func (p *parser) blending(f *Frame, h *Header, kind int, isFull bool) error {
	replaces, duration := true, uint32(0)
	if kind == frameRegular || kind == frameSkipProgressive {
		for i := range h.ExtraChannels + 1 {
			mode := p.integer(&blendForms)
			if h.ExtraChannels > 0 && (mode == blendAlpha || mode == blendMultiplyAdd) {
				p.integer(&blendForms) // The alpha channel.
			}
			if h.ExtraChannels > 0 && mode >= blendAlpha && mode <= blendMultiply {
				p.bits.Skip(1)
			}
			if i == 0 {
				replaces = mode == blendReplace && isFull
			}
			if !replaces {
				p.bits.Skip(2)
			}
			if err := p.check(); err != nil {
				return err
			}
		}
		if h.Animated {
			duration = p.integer(&durationForms)
		}
		if h.HasTimecodes {
			p.bits.Skip(32)
		}
		f.IsLast = p.bits.Flag()
	} else {
		f.IsLast = false
	}
	saveAs := uint32(0)
	if kind != frameLow && !f.IsLast {
		saveAs = p.bits.Bits(2)
	}
	if kind == frameReference || replaces && !f.IsLast && (duration == 0 || saveAs != 0) && kind != frameLow {
		p.bits.Skip(1)
	}
	nameSize := 8 * int(p.integer(&nameForms))
	if p.bits.Left() < nameSize {
		return ErrShort
	}
	p.bits.Skip(nameSize)
	return nil
}

// filters reads the parameters of the filters and the extensions.
//
// Parameters:
//   - isModular: true if the frame has the modular form.
func (p *parser) filters(isModular bool) error {
	usual := p.bits.Flag()
	if !usual && p.bits.Flag() && p.bits.Flag() {
		p.bits.Skip(16 * 6)
	}
	if err := p.check(); err != nil {
		return err
	}
	if !usual {
		if iterations := p.bits.Bits(2); iterations != 0 {
			if !isModular && p.bits.Flag() {
				p.bits.Skip(16 * 8)
			}
			if p.bits.Flag() {
				p.bits.Skip(3*16 + 32)
			}
			if p.bits.Flag() {
				if !isModular {
					p.bits.Skip(16)
				}
				p.bits.Skip(3 * 16)
			}
			if err := p.check(); err != nil {
				return err
			}
			if isModular {
				p.bits.Skip(16)
			}
		}
		if err := p.skipFrameExtensions(); err != nil {
			return err
		}
	}
	return p.skipFrameExtensions()
}

// skipFrameExtensions ignores the extensions of a frame. Extensions that end with the data are also correct.
func (p *parser) skipFrameExtensions() error {
	extensions, size := p.long(), uint64(0)
	if err := p.check(); err != nil || extensions == 0 {
		return err
	}
	for i := range 64 {
		if extensions>>i&1 != 0 {
			size += p.long()
		}
		if err := p.check(); err != nil {
			return err
		}
	}
	if uint64(p.bits.Left()) < size {
		return ErrShort
	}
	p.bits.Skip(int(size))
	return nil
}

// skipPermutation ignores the order of the sections.
//
// Parameters:
//   - sections: the number of sections.
func (p *parser) skipPermutation(sections uint32) error {
	const contexts = 8
	d, err := newEntropyDecoder(p, contexts)
	if err != nil {
		return err
	}
	if err := p.check(); err != nil {
		return err
	}
	// next reads a number. The context depends on the number of bits of the number before it.
	next := func(last uint32) (uint32, error) { return d.next(min(contexts-1, bits.Len32(last))) }
	count, err := next(sections)
	if err != nil || count > sections {
		return avutil.ErrInvalidData
	}
	last := uint32(0)
	for range count {
		if last, err = next(last); err == nil {
			err = p.check()
		}
		if err != nil {
			return err
		}
	}
	return nil
}
