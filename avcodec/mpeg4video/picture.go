// The header of a picture of MPEG-4 video
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2002-2010 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/mpeg4videodec.c in FFmpeg 9.1.

package mpeg4video

import (
	"github.com/avsuite-go/ffmpeg/avcodec/mpegtables"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// PictureHeader has the properties of a picture.
type PictureHeader struct {
	Type           avutil.PictureType
	Time           int64 // The unit is the inverse of the numerator of the frame rate.
	RoundsDown     bool
	MeanLimit      int // The mean values have their own codes if the quantizer is less than this number.
	TopFirst       bool
	AlternateScan  bool
	Quantizer      int
	ForwardSize    int // The sizes of the vectors.
	BackwardSize   int
	Warp           Warp
	Distance       int // The time between the last I- or P-picture and the one before it.
	Position       int // The time between the B-picture and the I- or P-picture before it.
	FieldDistance  int // The same times. The unit is one field.
	FieldPosition  int
	MeanPrecision  int // The number of additional bits of the mean values in the profile for studios.
	LevelPrecision int // The same for the other coefficients.
	IsNonlinear    bool
}

// pictureTypes gives the type of a picture for each code.
var pictureTypes = [4]avutil.PictureType{avutil.PictureI, avutil.PictureP, avutil.PictureB, avutil.PictureS}

// readPicture reads the header of a picture.
//
// Parameters:
//   - r: the header.
//   - isComplete: refer to [Headers.read].
func (h *Headers) readPicture(r *bitio.Reader, isComplete bool) error {
	l, p := &h.Layer, &h.PictureHeader
	p.Type = pictureTypes[r.Bits(2)]
	if p.Type == avutil.PictureB && h.LowDelay && !l.HasControl {
		h.LowDelay = false // The header of the layer is not correct.
	}
	if err := h.readTime(r); err != nil {
		return err
	}
	r.Skip(1)
	if h.IsRepeated = !r.Flag(); h.IsRepeated {
		return ErrNotCoded
	}
	if l.usesFeedback {
		h.skipFeedback(r)
	}
	p.RoundsDown = l.Shape != ShapeBinaryOnly && h.predicts() && r.Flag()
	if l.Shape != ShapeRectangle {
		if l.Sprites != SpriteStatic || p.Type != avutil.PictureI {
			r.Skip(3*14 + 13) // The size and the position.
		}
		r.Skip(1)
		if r.Flag() {
			r.Skip(8)
		}
	}
	if l.Shape != ShapeBinaryOnly {
		r.Skip(l.complexityInfo[0])
		if p.Type != avutil.PictureI {
			r.Skip(l.complexityInfo[1])
		}
		if p.Type == avutil.PictureB {
			r.Skip(l.complexityInfo[2])
		}
		if r.Left() < 3 {
			return invalid("size of the picture header")
		}
		p.MeanLimit = int(mpegtables.MeanLimits[r.Bits(3)])
		if p.AlternateScan = false; l.IsInterlaced {
			p.TopFirst, p.AlternateScan = r.Flag(), r.Flag()
		}
	}
	if isComplete {
		if err := h.readSizes(r); err != nil {
			return err
		}
		if h.pictures == 0 {
			h.fixDelay()
		}
	}
	h.pictures++
	return nil
}

// predicts tells if the picture has a prediction from one other picture.
func (h *Headers) predicts() bool {
	return h.Type == avutil.PictureP || h.HasGlobalMotion()
}

// HasGlobalMotion tells if the picture can use the motion of the complete picture.
func (h *Headers) HasGlobalMotion() bool {
	return h.Type == avutil.PictureS && h.Sprites == SpriteGlobal
}

// roundedDivision divides a number and rounds the result to the nearest number.
//
// Parameters:
//   - v: the number.
//   - by: the divisor. It is more than zero.
func roundedDivision(v, by int64) int64 {
	if v < 0 {
		return (v - by>>1) / by
	}
	return (v + by>>1) / by
}

// readTime reads the time of a picture.
//
// Parameters:
//   - r: the header after the type.
func (h *Headers) readTime(r *bitio.Reader) error {
	l, p := &h.Layer, &h.PictureHeader
	seconds := int64(0)
	for r.Flag() {
		seconds++
	}
	r.Skip(1)
	if l.TimeBits == 0 || r.Peek(l.TimeBits+1)&1 == 0 {
		l.TimeBits = h.guessTimeBits(r)
	}
	units, increment := int64(h.FrameRate.Num), int64(r.Bits(l.TimeBits))

	if p.Type != avutil.PictureB {
		h.before = h.seconds
		h.seconds += seconds
		p.Time = h.seconds*units + increment
		if h.FixesTimes && p.Time < h.lastTime {
			h.seconds++
			p.Time += units
		}
		p.Distance, h.lastTime = int(uint16(p.Time-h.lastTime)), p.Time
		return nil
	}
	p.Time = (h.before+seconds)*units + increment
	p.Position = int(uint16(int64(p.Distance) - (h.lastTime - p.Time)))
	if p.Distance <= p.Position || p.Position == 0 {
		return ErrNotCoded // The order of the pictures is not correct. A decoder drops this one.
	}
	if h.unit == 0 {
		h.unit = p.Position
	}
	first := roundedDivision(h.lastTime-int64(p.Distance), int64(h.unit))
	p.FieldDistance = int(uint16(2 * (roundedDivision(h.lastTime, int64(h.unit)) - first)))
	p.FieldPosition = int(uint16(2 * (roundedDivision(p.Time, int64(h.unit)) - first)))
	if p.FieldDistance <= p.FieldPosition || p.FieldPosition <= 1 {
		p.FieldDistance, p.FieldPosition = 4, 2
		if l.IsInterlaced {
			return ErrNotCoded
		}
	}
	return nil
}

// guessTimeBits finds the size of the time in a picture header, if there is no correct header of the layer.
//
// Parameters:
//   - r: the picture header.
func (h *Headers) guessTimeBits(r *bitio.Reader) (size int) {
	predicted := h.predicts()
	for size = 1; size < 16; size++ {
		if predicted && r.Peek(size+6)&0x37 == 0x30 || !predicted && r.Peek(size+5)&0x1F == 0x18 {
			break
		}
	}
	return size
}

// skipFeedback skips the numbers for the messages of the receiver.
//
// Parameters:
//   - r: the header.
func (h *Headers) skipFeedback(r *bitio.Reader) {
	size := min(h.TimeBits+3, 15)
	r.Skip(size)
	if r.Flag() {
		r.Skip(size)
	}
	r.Skip(1)
}

// readSizes reads the last part of the header of a picture: the global motion, the quantizer and the sizes of the vectors.
//
// Parameters:
//   - r: the header.
func (h *Headers) readSizes(r *bitio.Reader) error {
	l, p := &h.Layer, &h.PictureHeader
	if p.Type == avutil.PictureS {
		if l.Sprites == 0 || l.Sprites > SpriteGlobal {
			p.Warp = Warp{Points: p.Warp.Points, Shift: p.Warp.Shift}
		} else if err := h.readWarp(r); err != nil {
			return err
		}
	}
	p.ForwardSize, p.BackwardSize = 1, 1
	if l.Shape == ShapeBinaryOnly {
		return nil
	}
	if p.Quantizer = int(r.Bits(l.quantizerBits())); p.Quantizer == 0 {
		return invalid("quantizer")
	}
	if p.Type != avutil.PictureI {
		if p.ForwardSize = int(r.Bits(3)); p.ForwardSize == 0 {
			p.ForwardSize = 1
			return invalid("size of the vectors")
		}
	}
	if p.Type == avutil.PictureB {
		if p.BackwardSize = int(r.Bits(3)); p.BackwardSize == 0 {
			p.BackwardSize = 1
			return invalid("size of the vectors")
		}
	}
	if l.isScalable {
		if l.improvesPart {
			r.Skip(1)
		}
		r.Skip(2)
	} else if l.Shape != ShapeRectangle && p.Type != avutil.PictureI {
		r.Skip(1)
	}
	return nil
}

// quantizerBits returns the size of a quantizer. Some streams do not have a correct header of the layer.
func (l *Layer) quantizerBits() int {
	if l.QuantizerBits == 0 {
		return usualQuantizerBits
	}
	return l.QuantizerBits
}

// ReadSliceHeader reads the header of a slice after its marker. It returns the number of the first macroblock and the quantizer,
// which is zero if it does not change. The number is zero if the header is damaged.
//
// Parameters:
//   - r: the header.
//   - numberBits: the size of the number of a macroblock.
//   - count: the number of the macroblocks.
func (h *Headers) ReadSliceHeader(r *bitio.Reader, numberBits, count int) (first, quantizer int) {
	l := &h.Layer
	hasMore := l.Shape != ShapeRectangle && r.Flag()
	if first = int(r.Bits(numberBits)); first == 0 || first >= count {
		return 0, 0
	}
	if l.Shape != ShapeBinaryOnly {
		quantizer = int(r.Bits(l.quantizerBits()))
	}
	if l.Shape == ShapeRectangle {
		hasMore = r.Flag()
	}
	if hasMore {
		// This is a copy of the header of the picture.
		for r.Flag() {
		}
		r.Skip(1 + l.TimeBits + 1 + 2)
		if l.Shape != ShapeBinaryOnly {
			r.Skip(3)
			if h.HasGlobalMotion() && h.readWarp(r) != nil {
				return 0, quantizer
			}
			if h.Type != avutil.PictureI {
				r.Skip(3)
			}
			if h.Type == avutil.PictureB {
				r.Skip(3)
			}
		}
	}
	if l.usesFeedback {
		h.skipFeedback(r)
	}
	return first, quantizer
}

// MarkerZeros returns the number of the zeros at the start of the marker of a slice.
func (h *Headers) MarkerZeros() int {
	switch h.Type {
	case avutil.PictureI:
		return 16
	case avutil.PictureB:
		return max(h.ForwardSize, h.BackwardSize, 2) + 15
	}
	return h.ForwardSize + 15
}
