// The header of a layer of MPEG-4 video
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

// Ported to Go from libavcodec/mpeg4videodec.c and libavcodec/mpeg4videodefs.h in FFmpeg 9.1.

package mpeg4video

import (
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/h263"
	"github.com/avsuite-go/ffmpeg/avcodec/mpegtables"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are the types of video objects.
const (
	typeSimple         = 1
	typeSimpleStudio   = 14
	typeCoreStudio     = 15
	typeAdvancedSimple = 17
)

// These are the shapes of a picture.
const (
	ShapeRectangle = iota
	shapeBinary
	ShapeBinaryOnly
	shapeGray
)

// These are the values of [Layer.Sprites].
const (
	SpriteStatic = 1
	SpriteGlobal = 2 // Global motion compensation.
)

// Matrix is a quantization matrix. The index is the position in the block.
type Matrix [64]uint16

// Layer contains the header of a video object layer (VOL).
type Layer struct {
	ObjectType    int
	Shape         int
	HasControl    bool // The header tells if there are B-pictures.
	TimeBits      int  // The size of the time in a picture header.
	IsInterlaced  bool // The pictures can have fields.
	Sprites       int
	Points        int  // The number of points of the global motion.
	Accuracy      int  // The number of fraction bits of these points minus one.
	QuantizerBits int  // The size of a quantizer.
	HasMatrices   bool // The quantizer uses matrices, as in MPEG-2.
	Intra, Inter  Matrix
	QuarterSample bool // The unit of motion is one quarter of a pixel.
	HasMarkers    bool // There are markers between the slices.
	HasPartitions bool // The slices have the motion, the mean values and the coefficients after each other.
	IsReversible  bool // The codes of the coefficients permit to read them backward.

	IsStudio    bool // The headers have the syntax of the profile for studios.
	IsRGB       bool
	ChromaIntra Matrix // Only the profile for studios uses this matrix.

	usesFeedback   bool   // The picture headers have numbers for the messages of the receiver.
	isScalable     bool   // The pictures improve those of a different layer.
	improvesPart   bool   // The layer improves only a part of the picture.
	complexityInfo [3]int // The number of bits in a picture header about the complexity: for all pictures, for all but the I-pictures, and for B-pictures.
}

// readLayer reads the header of a video object layer.
//
// Parameters:
//   - stream: the format of the stream.
//   - r: the header.
func (h *Headers) readLayer(stream *avcodec.Parameters, r *bitio.Reader) error {
	l := &h.Layer
	r.Skip(1)
	l.ObjectType = int(r.Bits(8))
	if l.ObjectType == typeCoreStudio || l.ObjectType == typeSimpleStudio {
		if stream.Profile.Or(profileStudio) != profileStudio {
			return invalid("profile")
		}
		l.IsStudio, stream.Profile = true, avcodec.KnownGrade(profileStudio)
		return h.readStudioLayer(stream, r)
	}
	if l.IsStudio {
		return unsupported("different profiles")
	}

	version := uint32(1)
	if r.Flag() {
		version = r.Bits(4)
		r.Skip(3)
	}
	stream.SampleAspect = h263.ReadAspect(r)
	if l.HasControl = r.Flag(); l.HasControl {
		r.Skip(2) // The chroma format.
		h.LowDelay = r.Flag()
		if r.Flag() {
			r.Skip(79) // The model of the buffer.
		}
	} else if h.pictures == 0 {
		h.LowDelay = l.ObjectType == typeSimple || l.ObjectType == typeAdvancedSimple
	}
	if l.Shape = int(r.Bits(2)); l.Shape == shapeGray && version != 1 {
		r.Skip(4)
	}
	r.Skip(1)
	units := r.Bits(16)
	h.FrameRate.Num = int(units)
	if stream.FrameRate = h.FrameRate; units == 0 {
		return invalid("frame rate")
	}
	l.TimeBits = max(bits.Len32(units-1), 1)
	r.Skip(1)
	h.FrameRate.Den = 1
	if r.Flag() { // The frame rate is constant.
		h.FrameRate.Den = int(r.Bits(l.TimeBits))
	}
	stream.FrameRate = h.FrameRate
	h.unit = 0
	if l.Shape == ShapeBinaryOnly {
		return nil
	}
	if l.Shape == ShapeRectangle {
		h.readSize(r, 13)
	}
	return l.readTools(r, version)
}

// readSize reads the size of the picture.
//
// Parameters:
//   - r: the header.
//   - size: the number of bits of the width and the height.
func (h *Headers) readSize(r *bitio.Reader, size int) {
	r.Skip(1)
	width := int(r.Bits(size))
	r.Skip(1)
	height := int(r.Bits(size))
	r.Skip(1)
	if width != 0 && height != 0 && (h.Width == 0 || h.IsStudio || h.Tag != "MP4S") {
		h.Width, h.Height = width, height
	}
}

// readTools reads the part of a layer header about the tools of the codec.
//
// Parameters:
//   - r: the header.
//   - version: the version of the syntax.
func (l *Layer) readTools(r *bitio.Reader, version uint32) error {
	l.IsInterlaced = r.Flag()
	r.Skip(1) // Overlapped blocks. No profile permits them.
	l.Sprites = int(r.Bits(1))
	if version != 1 {
		l.Sprites = l.Sprites<<1 | int(r.Bits(1))
	}
	if l.Sprites == SpriteStatic || l.Sprites == SpriteGlobal {
		if l.Sprites == SpriteStatic {
			r.Skip(4 * 14) // The size and the position.
		}
		if l.Points = int(r.Bits(6)); l.Points > 3 {
			l.Points = 0
			return invalid("number of points for the global motion")
		}
		l.Accuracy = int(r.Bits(2))
		r.Skip(1) // The brightness can change.
		if l.Sprites == SpriteStatic {
			r.Skip(1)
		}
	}
	l.QuantizerBits = usualQuantizerBits
	if r.Flag() {
		if size := int(r.Bits(4)); size >= 3 && size <= 9 {
			l.QuantizerBits = size
		}
		r.Skip(4) // The size of a sample.
	}
	if l.HasMatrices = r.Flag(); l.HasMatrices {
		l.setUsualMatrices()
		for _, m := range []*Matrix{&l.Intra, &l.Inter} {
			if r.Flag() && !m.read(r) {
				return invalid("quantization matrix")
			}
		}
	}
	l.QuarterSample = version != 1 && r.Flag()
	if r.Left() < 4 {
		return invalid("size of the layer header")
	}
	l.readComplexity(r)
	l.HasMarkers = !r.Flag()
	if l.HasPartitions = r.Flag(); l.HasPartitions {
		l.IsReversible = r.Flag()
	}
	l.usesFeedback = version != 1 && r.Flag()
	if l.usesFeedback {
		r.Skip(3)
	}
	if version != 1 {
		r.Skip(1) // Pictures with a smaller resolution.
	}
	l.isScalable = r.Flag()
	if l.isScalable {
		r.Skip(6)
		for range 4 {
			if r.Bits(5) == 0 {
				l.isScalable = false // Some encoders write an incorrect header.
			}
		}
		l.improvesPart = r.Flag()
	}
	return nil
}

// usualQuantizerBits is the size of a quantizer if the header does not have it.
const usualQuantizerBits = 5

// setUsualMatrices selects the matrices for a stream that does not have its own.
func (l *Layer) setUsualMatrices() {
	for i := range l.Intra {
		l.Intra[i], l.Inter[i] = uint16(mpegtables.MPEG4IntraMatrix[i]), uint16(mpegtables.MPEG4InterMatrix[i])
	}
	l.ChromaIntra = l.Intra
}

// read reads a matrix. A zero tells that the last value is also that of the remaining positions. The result is false if the data
// is too short.
//
// Parameters:
//   - r: the header.
func (m *Matrix) read(r *bitio.Reader) bool {
	last := uint16(0)
	isComplete := false
	for _, at := range mpegtables.ZigzagOrder {
		if !isComplete {
			if r.Left() < 8 {
				return false
			}
			if v := uint16(r.Bits(8)); v != 0 {
				last = v
			} else {
				isComplete = true
			}
		}
		m[at] = last
	}
	return true
}

// readComplexity reads which information about the complexity is in the headers of the pictures.
//
// Parameters:
//   - r: the header.
func (l *Layer) readComplexity(r *bitio.Reader) {
	if r.Flag() {
		l.complexityInfo = [3]int{}
		return
	}
	start := r.Position()
	method := r.Bits(2)
	if method > 1 {
		return
	}
	// add reads flags. Each one tells that a number is in the headers.
	//
	// The parameter users has one digit for each flag: the index in complexityInfo.
	add := func(users string) {
		for _, user := range users {
			l.complexityInfo[user-'0'] += 8 * int(r.Bit())
		}
	}
	addPart := func(users string) {
		if !r.Flag() {
			add(users)
		}
	}
	addPart("000000")
	addPart("0110")
	if !r.Flag() {
		r.SetPosition(start)
		l.complexityInfo = [3]int{}
		return
	}
	if !r.Flag() {
		add("000")
		l.complexityInfo[0] += 4 * int(r.Bit())
	}
	addPart("112111")
	if !r.Flag() {
		r.SetPosition(start)
		l.complexityInfo = [3]int{}
		return
	}
	if method == 1 {
		add("01")
	}
}
