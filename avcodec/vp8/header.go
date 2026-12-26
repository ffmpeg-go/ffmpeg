// Headers of VP7 and VP8 frames
// Copyright (C) 2010 David Conrad
// Copyright (C) 2010 Ronald S. Bultje
// Copyright (C) 2010 Fiona Glaser
// Copyright (C) 2012 Daniel Kang
// Copyright (C) 2014 Peter Ross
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

// Ported to Go from libavcodec/vp8.c in FFmpeg 9.1.

package vp8

import (
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avcodec/vpx"
)

// header has the properties of a frame. Frames change only some of them.
type header struct {
	isKey                       bool
	isHidden                    bool
	profile                     uint8
	mover                       mover
	hasOtherColors, isFullRange bool

	isSegmented   bool
	hasSegments   bool // The macroblocks have the numbers of their segments.
	isAbsolute    bool // The values of the segments replace those of the frame.
	segmentFactor [4]int
	segmentLevel  [4]int
	segments      []uint8 // For each macroblock of the current frame.
	lastSegments  []uint8
	quantizers    [4]quantizer // For each segment.
	features      [4]feature

	isSimple    bool // The loop filter changes only luma.
	level       int  // The strength of the loop filter.
	sharpness   int
	hasChanges  bool // The level depends on the frame and the mode of the macroblock.
	frameChange [frames]int
	modeChange  [modes]int

	newGolden, newAlternate int // The index of the frame that replaces the reference.
	replacesPrevious        bool
	isOpposite              [frames]bool // The vectors for this frame have the opposite sign.
	keepsModel              bool
	canSkip                 bool
}

// quantizer has the factors of the coefficients, for the first coefficient and for the others.
type quantizer struct{ luma, means, chroma [2]int32 }

// feature is a property of macroblocks in VP7. FFmpeg does not use the features.
type feature struct {
	enabled bool
	present uint8 // The probability.
	index   [3]uint8
}

// readSigned decodes a number with a sign, which can be missing.
//
// Parameters:
//   - c: the coder.
//   - bits: the number of bits without the sign.
func readSigned(c *vpx.Coder, bits int) int {
	if !c.Bit(128) {
		return 0
	}
	v := c.Bits(bits)
	if c.Bit(128) {
		v = -v
	}
	return v
}

// readOr decodes a number that can be missing.
//
// Parameters:
//   - c: the coder.
//   - bits: the number of bits.
//   - other: the result for a missing number.
func readOr(c *vpx.Coder, bits, other int) int {
	if c.Bit(128) {
		return c.Bits(bits)
	}
	return other
}

// startKey changes the values that a key frame starts again.
//
// Parameters:
//   - vectors: the probabilities of the vectors.
func (d *decoder) startKey(vectors *[2][19]uint8) {
	d.newGolden, d.newAlternate = current, current
	m := &d.model
	for kind := range m.tokens {
		for i, band := range bands {
			m.tokens[kind][i] = firstTokens[kind][band]
		}
	}
	m.modes, m.chroma, m.vectors = firstModeModel, firstChromaModel, *vectors
	d.isSegmented, d.hasSegments, d.isAbsolute = false, false, false
	d.segmentFactor, d.segmentLevel = [4]int{}, [4]int{}
	d.hasChanges, d.frameChange, d.modeChange = false, [frames]int{}, [modes]int{}
}

// readTokenModel decodes the changes of the probabilities of the coefficients.
func (d *decoder) readTokenModel() {
	c := &d.coder
	for kind := range tokenChanges {
		for band := range tokenChanges[kind] {
			for context := range tokenChanges[kind][band] {
				for node, change := range tokenChanges[kind][band][context] {
					if !c.Bit(change) {
						continue
					}
					p := uint8(c.Bits(8))
					for i, other := range bands {
						if int(other) == band {
							d.model.tokens[kind][i][context][node] = p
						}
					}
				}
			}
		}
	}
}

// readModel decodes the changes of the probabilities of the modes and the vectors.
//
// Parameters:
//   - size: the number of probabilities for a component of a vector.
func (d *decoder) readModel(size int) {
	c, m := &d.coder, &d.model
	if c.Bit(128) {
		for i := range m.modes {
			m.modes[i] = uint8(c.Bits(8))
		}
	}
	if c.Bit(128) {
		for i := range m.chroma {
			m.chroma[i] = uint8(c.Bits(8))
		}
	}
	for i := range m.vectors {
		for j := range size {
			if c.Bit(vectorChanges[i][j]) {
				m.vectors[i][j] = uint8(max(c.Bits(7)<<1, 1))
			}
		}
	}
}

// setCoder prepares the coder for the header and the modes. It returns the data after them.
//
// Parameters:
//   - data: the packet after the first bytes.
//   - size: the number of bytes for the coder.
func (d *decoder) setCoder(data []byte, size int) ([]byte, error) {
	var ok bool
	if d.coder, ok = vpx.NewCoder(data, size); !ok {
		return nil, picture.Invalid("size of the header")
	}
	return data[size:], nil
}

// addPart adds a coder for the coefficients.
//
// Parameters:
//   - data: the data of the coder and the subsequent coders.
//   - size: the number of bytes for the coder.
func (d *decoder) addPart(data []byte, size int) error {
	c, ok := vpx.NewCoder(data, size)
	if !ok || size > len(data) {
		return picture.Invalid("size of the coefficients")
	}
	d.parts = append(d.parts, c)
	return nil
}

// little24 reads a number with three bytes.
//
// Parameters:
//   - data: the bytes. The first one is the lowest one.
func little24(data []byte) int { return int(data[0]) | int(data[1])<<8 | int(data[2])<<16 }
