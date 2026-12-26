// MPEG-4 video headers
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

// Package mpeg4video contains the parts of MPEG-4 part 2 video that the program needs without a decoder.
package mpeg4video

import (
	"fmt"
	"math/bits"
	"regexp"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/h263"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are the start codes.
const (
	codeFirstLayer   = 0x120
	codeLastLayer    = 0x12F
	codeSequence     = 0x1B0
	codeUserData     = 0x1B2
	codeGroup        = 0x1B3
	codeVisualObject = 0x1B5
	codePicture      = 0x1B6
	codeSlice        = 0x1B7
	codeExtension    = 0x1B8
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
	shapeRectangle = iota
	shapeBinary
	shapeBinaryOnly
	shapeGray
)

// These are the values of layer.sprites.
const (
	spriteStatic = 1
	spriteGlobal = 2 // Global motion compensation.
)

// profileStudio is the profile for studios. Its headers have a different syntax.
const profileStudio = 14

// layer contains the header of a video object layer (VOL).
type layer struct {
	objectType int
	shape      int
	hasControl bool // The header tells if there are B pictures.
	timeBits   int  // The size of the time in a picture header.
	sprites    int
	studio     bool // The headers have the syntax of the profile for studios.
}

// Headers reads the headers of a stream and keeps the information that the next pictures need.
type Headers struct {
	Width, Height int
	LowDelay      bool // There are no B pictures.
	QuarterSample bool // The unit of motion is one quarter of a pixel.
	Packed        bool // A packet can contain more than one picture, as in the files of DivX.
	Picture       avutil.PictureType
	Time          int64           // The time of the last picture. The unit is the inverse of the numerator of the frame rate.
	FrameRate     avutil.Rational // The numerator is the number of time units in one second.

	layer    layer
	hasDivX  bool  // The encoder is DivX.
	pictures int   // The number of pictures that the function read.
	seconds  int64 // The time in seconds of the last I or P picture, and of the one before it.
	before   int64
	lastTime int64 // The time of the last I or P picture.
	distance int64 // The time between that picture and the one before it.
}

// invalid returns an error for incorrect data.
//
// Parameters:
//   - what: the part of the data that is incorrect.
func invalid(what string) error {
	return fmt.Errorf("MPEG-4 video: %s: %w", what, avutil.ErrInvalidData)
}

// unsupported returns an error for data that FFmpeg also cannot read.
//
// Parameters:
//   - what: the part of the data that is not supported.
func unsupported(what string) error {
	return fmt.Errorf("MPEG-4 video with %s: %w", what, avutil.ErrUnsupported)
}

// Read reads all headers up to the first picture.
//
// Parameters:
//   - stream: the format of the stream. The function sets the properties that it finds.
//   - data: the packet or the extradata.
//   - isExtradata: true if it is not an error that data does not contain a picture.
func (h *Headers) Read(stream *avcodec.Parameters, data []byte, isExtradata bool) error {
	if !h.layer.studio && stream.BitsPerRawSample != 8 {
		stream.BitsPerRawSample = 0
	}
	hasLayer := false
	r := bitio.NewReader(data)
	for {
		used, code := avcodec.NextCode(data[r.Position()/8:], 0xFF)
		r.Skip(8 * used)
		if code>>8 != 1 {
			if isExtradata || len(data) == 1 {
				return nil // DivX writes one byte for a picture that is the same as the last picture.
			}
			return invalid("no picture")
		}
		switch {
		case code >= codeFirstLayer && code <= codeLastLayer:
			if hasLayer {
				continue
			}
			hasLayer = true
			if err := h.readLayer(stream, &r); err != nil {
				return err
			}
		case code == codeUserData:
			h.readUserData(&r)
		case code == codeGroup:
			if r.Peek(23) != 0 {
				hours, minutes := r.Bits(5), r.Bits(6)
				r.Skip(1)
				h.seconds = int64(r.Bits(6)) + 60*(int64(minutes)+60*int64(hours))
			}
		case code == codeSequence:
			profile, level := int(r.Bits(4)), int(r.Bits(4))
			if profile == 0 && level == 8 {
				level = 0
			}
			switch {
			case profile == profileStudio && level > 0 && level < 9:
				h.layer.studio = true
			case h.layer.studio:
				return unsupported("different profiles")
			}
			stream.Profile, stream.Level = avcodec.KnownGrade(profile), avcodec.KnownGrade(level)
		case code == codeVisualObject:
			if err := h.readVisualObject(stream, &r); err != nil {
				return err
			}
		case code == codePicture:
			if h.layer.studio {
				return h.readStudioPicture(stream, &r)
			}
			return h.readPicture(&r)
		}
		if r.Align(); r.Left() < 0 {
			r.SetPosition(8 * len(data))
		}
	}
}

// readVisualObject reads the header with the colors.
//
// Parameters:
//   - stream: the format of the stream.
//   - r: the header.
func (h *Headers) readVisualObject(stream *avcodec.Parameters, r *bitio.Reader) error {
	const video, stillTexture = 1, 2
	if h.layer.studio {
		r.Skip(4)
		if r.Bits(4) != video {
			return unsupported("an object that is not video")
		}
		return nil
	}
	if r.Flag() {
		r.Skip(7)
	}
	if kind := r.Bits(4); kind != video && kind != stillTexture || !r.Flag() {
		return nil
	}
	r.Skip(3)
	stream.Color.Range = avutil.RangeLimited
	if r.Flag() {
		stream.Color.Range = avutil.RangeFull
	}
	if r.Flag() {
		stream.Color.Primaries = avutil.FromColorCode[avutil.ColorPrimaries](int(r.Bits(8)))
		stream.Color.Transfer = avutil.FromColorCode[avutil.ColorTransfer](int(r.Bits(8)))
		stream.Color.Space = avutil.FromColorCode[avutil.ColorSpace](int(r.Bits(8)))
	}
	return nil
}

// readLayer reads the header of a video object layer.
//
// Parameters:
//   - stream: the format of the stream.
//   - r: the header.
func (h *Headers) readLayer(stream *avcodec.Parameters, r *bitio.Reader) error {
	l := &h.layer
	r.Skip(1)
	l.objectType = int(r.Bits(8))
	if l.objectType == typeCoreStudio || l.objectType == typeSimpleStudio {
		if stream.Profile.Or(profileStudio) != profileStudio {
			return invalid("profile")
		}
		l.studio, stream.Profile = true, avcodec.KnownGrade(profileStudio)
		return h.readStudioLayer(stream, r)
	}
	if l.studio {
		return unsupported("different profiles")
	}

	version := uint32(1)
	if r.Flag() {
		version = r.Bits(4)
		r.Skip(3)
	}
	stream.SampleAspect = h263.ReadAspect(r)
	if l.hasControl = r.Flag(); l.hasControl {
		r.Skip(2) // The chroma format.
		h.LowDelay = r.Flag()
		if r.Flag() {
			r.Skip(79) // The model of the buffer.
		}
	} else if h.pictures == 0 {
		h.LowDelay = l.objectType == typeSimple || l.objectType == typeAdvancedSimple
	}
	if l.shape = int(r.Bits(2)); l.shape == shapeGray && version != 1 {
		r.Skip(4)
	}
	r.Skip(1)
	units := r.Bits(16)
	h.FrameRate.Num = int(units)
	if stream.FrameRate = h.FrameRate; units == 0 {
		return invalid("frame rate")
	}
	l.timeBits = max(bits.Len32(units-1), 1)
	r.Skip(1)
	h.FrameRate.Den = 1
	if r.Flag() { // The frame rate is constant.
		h.FrameRate.Den = int(r.Bits(l.timeBits))
	}
	stream.FrameRate = h.FrameRate
	if l.shape == shapeBinaryOnly {
		return nil
	}
	if l.shape == shapeRectangle {
		h.readSize(r, 13)
	}
	return h.readTools(r, version)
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
	if width != 0 && height != 0 {
		h.Width, h.Height = width, height
	}
}

// readTools reads the part of a layer header about the tools of the codec.
//
// Parameters:
//   - r: the header.
//   - version: the version of the syntax.
func (h *Headers) readTools(r *bitio.Reader, version uint32) error {
	l := &h.layer
	r.Skip(2)
	l.sprites = int(r.Bits(1))
	if version != 1 {
		l.sprites = l.sprites<<1 | int(r.Bits(1))
	}
	if l.sprites == spriteStatic || l.sprites == spriteGlobal {
		if l.sprites == spriteStatic {
			r.Skip(4 * 14) // The size and the position.
		}
		if points := r.Bits(6); points > 3 {
			return invalid("number of points for the global motion")
		}
		r.Skip(3)
		if l.sprites == spriteStatic {
			r.Skip(1)
		}
	}
	if r.Flag() {
		r.Skip(8) // The precision of the samples.
	}
	if r.Flag() {
		for range 2 {
			if r.Flag() && !skipMatrix(r) {
				return invalid("quantization matrix")
			}
		}
	}
	h.QuarterSample = version != 1 && r.Flag()
	if r.Left() < 4 {
		return invalid("size of the layer header")
	}
	return nil // The other fields are only important for a decoder.
}

// skipMatrix skips a quantization matrix. The result is false if the data is too short.
//
// Parameters:
//   - r: the header.
func skipMatrix(r *bitio.Reader) bool {
	for range 64 {
		if r.Left() < 8 {
			return false
		}
		if r.Bits(8) == 0 {
			break
		}
	}
	return true
}

// readUserData finds the name of the encoder.
//
// Parameters:
//   - r: the data.
func (h *Headers) readUserData(r *bitio.Reader) {
	const most = 255
	var text []byte
	for len(text) < most && r.Left() > 0 && r.Peek(23) != 0 {
		text = append(text, byte(r.Bits(8)))
	}
	if found := divXName.FindSubmatch(text); found != nil {
		h.hasDivX, h.Packed = true, len(found[1]) > 0
	}
}

// divXName is the text that the encoder DivX writes. A letter p at the end means that packets can contain two pictures.
var divXName = regexp.MustCompile(`^DivX\s*\d+(?:Build|b)\s*\d+(p?)`)

// pictureTypes gives the type of a picture for each code.
var pictureTypes = [4]avutil.PictureType{avutil.PictureI, avutil.PictureP, avutil.PictureB, avutil.PictureS}

// readPicture reads the header of a picture.
//
// Parameters:
//   - r: the header.
func (h *Headers) readPicture(r *bitio.Reader) error {
	l := &h.layer
	h.Picture = pictureTypes[r.Bits(2)]
	if h.Picture == avutil.PictureB && h.LowDelay && !l.hasControl {
		h.LowDelay = false // The header of the layer is not correct.
	}
	seconds := int64(0)
	for r.Flag() {
		seconds++
	}
	r.Skip(1)
	if l.timeBits == 0 || r.Peek(l.timeBits+1)&1 == 0 {
		l.timeBits = h.guessTimeBits(r)
	}
	units, increment := int64(h.FrameRate.Num), int64(r.Bits(l.timeBits))

	if h.Picture == avutil.PictureB {
		h.Time = (h.before+seconds)*units + increment
		if left := h.lastTime - h.Time; left <= 0 || left >= h.distance {
			return nil // The order of the pictures is not correct. A decoder drops this one.
		}
	} else {
		h.before = h.seconds
		h.seconds += seconds
		h.Time = h.seconds*units + increment
		h.distance, h.lastTime = h.Time-h.lastTime, h.Time
	}
	r.Skip(1)
	if !r.Flag() {
		return nil // The picture has no data.
	}
	h.pictures++
	return nil
}

// guessTimeBits finds the size of the time in a picture header, if there is no correct header of the layer.
//
// Parameters:
//   - r: the picture header.
func (h *Headers) guessTimeBits(r *bitio.Reader) (size int) {
	predicted := h.Picture == avutil.PictureP || h.Picture == avutil.PictureS && h.layer.sprites == spriteGlobal
	for size = 1; size < 16; size++ {
		if predicted && r.Peek(size+6)&0x37 == 0x30 || !predicted && r.Peek(size+5)&0x1F == 0x18 {
			break
		}
	}
	return size
}

// next moves the reader to the next start code. The headers of the profile for studios need it.
//
// Parameters:
//   - r: the header.
func next(r *bitio.Reader) {
	for r.Align(); r.Left() >= 24 && r.Peek(24) != 1; {
		r.Skip(8)
	}
}

// readStudioLayer reads the header of a layer in the profile for studios.
//
// Parameters:
//   - stream: the format of the stream.
//   - r: the header.
func (h *Headers) readStudioLayer(stream *avcodec.Parameters, r *bitio.Reader) error {
	const chroma420, chroma422 = 1, 2
	r.Skip(4)
	h.layer.shape = int(r.Bits(2))
	r.Skip(5)
	if h.layer.shape != shapeRectangle {
		return unsupported("a shape that is not a rectangle")
	}
	isRGB, chroma := r.Flag(), r.Bits(2)
	if chroma <= chroma420 || isRGB && chroma == chroma422 {
		return invalid("chroma format")
	}
	if r.Bits(4) != 10 {
		return unsupported("this bit depth")
	}
	stream.BitsPerRawSample = 10
	switch {
	case isRGB:
		stream.PixelFormat = avutil.PixelFormatGBRP10LE
	case chroma == chroma422:
		stream.PixelFormat = avutil.PixelFormatYUV422P10LE
	default:
		stream.PixelFormat = avutil.PixelFormatYUV444P10LE
	}
	h.readSize(r, 14)
	stream.SampleAspect = h263.ReadAspect(r)
	r.Skip(4 + 3*16 + 3 + 12 + 16) // The frame rate, the bit rate and the model of the buffer.
	h.LowDelay = r.Flag()
	r.Skip(1)
	next(r)
	return nil
}

// readStudioPicture reads the header of a picture in the profile for studios.
//
// Parameters:
//   - stream: the format of the stream.
//   - r: the header.
func (h *Headers) readStudioPicture(stream *avcodec.Parameters, r *bitio.Reader) error {
	if stream.BitsPerRawSample == 0 {
		return invalid("no layer header")
	}
	if r.Left() > 32 {
		r.Skip(4*17 + 4 + 12) // The time code and the number of the picture.
		h.Picture = pictureTypes[r.Bits(2)]
	}
	h.pictures++
	return nil
}
