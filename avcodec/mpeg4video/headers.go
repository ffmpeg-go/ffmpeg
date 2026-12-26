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

// Package mpeg4video contains the parts of MPEG-4 part 2 video that the parser, the bitstream filter and
// the decoder need.
package mpeg4video

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"

	"github.com/avsuite-go/ffmpeg/avcodec"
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
	CodeSlice        = 0x1B7 // The start of a slice in the profile for studios.
	codeExtension    = 0x1B8
)

// ErrNotCoded tells that there is no data for a picture. The decoder shows the last picture again.
var ErrNotCoded = errors.New("no picture")

// Version is the version of the encoder that made a stream.
type Version struct {
	IsKnown       bool
	Number, Build int // Some encoders have only one of the numbers.
}

// Before tells if the stream is from an encoder with a smaller number.
//
// Parameters:
//   - number: the number.
func (v Version) Before(number int) bool { return v.IsKnown && v.Number < number }

// Headers reads the headers of a stream and keeps the information that the next pictures need.
type Headers struct {
	Layer
	PictureHeader
	Width, Height int
	LowDelay      bool // There are no B-pictures.
	Packed        bool // A packet can contain more than one picture, as in the files of DivX.
	DivX, Xvid    Version
	Lavc          Version         // The build of the encoder of FFmpeg.
	FrameRate     avutil.Rational // The numerator is the number of time units in one second.
	Tag           string          // The code of the codec in the file, if it is important.
	IsRepeated    bool            // The header of the last picture tells that it has no data.
	FixesTimes    bool            // The times of the I-pictures and the P-pictures are not always correct.

	pictures int   // The number of pictures that the function read.
	seconds  int64 // The time in seconds of the last I- or P-picture, and of the one before it.
	before   int64
	lastTime int64 // The time of the last I- or P-picture.
	unit     int   // The time between two fields or pictures, or zero if it is not known.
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

// Read reads all headers up to the first picture. It does not read the parts that only a decoder needs.
//
// Parameters:
//   - stream: the format of the stream. The function sets the properties that it finds.
//   - data: the packet or the extradata.
//   - isExtradata: true if it is not an error that data does not contain a picture.
func (h *Headers) Read(stream *avcodec.Parameters, data []byte, isExtradata bool) error {
	r := bitio.NewReader(data)
	if err := h.read(stream, &r, isExtradata, false); !errors.Is(err, ErrNotCoded) {
		return err
	}
	return nil
}

// ReadAll reads all headers up to the data of the first picture. The error is [ErrNotCoded] if that picture has no data.
//
// Parameters:
//   - stream, isExtradata: refer to [Headers.Read].
//   - r: the packet or the extradata.
func (h *Headers) ReadAll(stream *avcodec.Parameters, r *bitio.Reader, isExtradata bool) error {
	return h.read(stream, r, isExtradata, true)
}

// read reads all headers up to the first picture.
//
// Parameters:
//   - stream, r, isExtradata: refer to [Headers.ReadAll].
//   - isComplete: read all parts of the header of the picture.
func (h *Headers) read(stream *avcodec.Parameters, r *bitio.Reader, isExtradata, isComplete bool) error {
	h.IsRepeated = false
	size := r.Left()
	if !h.IsStudio && stream.BitsPerRawSample != 8 {
		stream.BitsPerRawSample = 0
	}
	if h.Tag == "WV1F" && r.Peek(24) == 'W'<<16|'V'<<8|'0' {
		r.Skip(24)
		if r.Bits(8) == 0xF0 {
			return h.readPicture(r, isComplete)
		}
	}
	hasLayer := false
	for {
		used, code := avcodec.NextCode(r.Rest(), 0xFF)
		r.Skip(8 * used)
		if code>>8 != 1 {
			switch {
			case size == 8 && (h.DivX.IsKnown || h.Xvid.IsKnown) || h.Tag == "QMP4":
				return ErrNotCoded // DivX writes one byte for a picture that is the same as the last picture.
			case isExtradata && r.Left() == 0:
				return nil
			}
			return invalid("no picture")
		}
		switch {
		case code >= codeFirstLayer && code <= codeLastLayer:
			if hasLayer {
				continue
			}
			hasLayer = true
			if err := h.readLayer(stream, r); err != nil {
				return err
			}
		case code == codeUserData:
			h.readUserData(r)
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
				h.IsStudio = true
			case h.IsStudio:
				return unsupported("different profiles")
			}
			stream.Profile, stream.Level = avcodec.KnownGrade(profile), avcodec.KnownGrade(level)
		case code == codeVisualObject:
			if err := h.readVisualObject(stream, r); err != nil {
				return err
			}
		case code == codePicture:
			if h.IsStudio {
				return h.readStudioPicture(stream, r)
			}
			return h.readPicture(r, isComplete)
		}
		r.Align()
	}
}

// readVisualObject reads the header with the colors.
//
// Parameters:
//   - stream: the format of the stream.
//   - r: the header.
func (h *Headers) readVisualObject(stream *avcodec.Parameters, r *bitio.Reader) error {
	const video, stillTexture = 1, 2
	if h.IsStudio {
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

// These are the texts of the encoders.
var (
	divXText = regexp.MustCompile(`^DivX\s*(\d+)(?:Build|b)\s*(\d+)(p?)`) // A letter p tells that packets can contain two pictures.
	xvidText = regexp.MustCompile(`^XviD\s*(\d+)`)
	lavcText = regexp.MustCompile(`^Lavc\s*(\d+)\.\s*(\d+)\.\s*(\d+)`)
	// These are the texts of old versions of FFmpeg.
	buildText = regexp.MustCompile(`^FFmpe[^b]+b\s*(\d+)`)
	longText  = regexp.MustCompile(`^FFmpeg\s*v\s*\d+\.\s*\d+\.\s*\d+\s*/\s*libavcodec\s*build:\s*(\d+)`)
)

// readUserData finds the name of the encoder.
//
// Parameters:
//   - r: the data.
func (h *Headers) readUserData(r *bitio.Reader) {
	const most, firstBuild = 255, 4600
	var text []byte
	isComplete := false // The text ends with a zero.
	for read := 0; read < most && r.Left() > 0 && r.Peek(23) != 0; read++ {
		c := byte(r.Bits(8))
		if isComplete = isComplete || c == 0; !isComplete {
			text = append(text, c)
		}
	}
	// number returns a number in the text.
	number := func(digits []byte) int {
		n, _ := strconv.ParseInt(string(digits), 10, 32) // The largest number replaces a number that is too large.
		return int(n)
	}
	if found := divXText.FindSubmatch(text); found != nil {
		h.DivX, h.Packed = Version{true, number(found[1]), number(found[2])}, len(found[3]) > 0
	}
	if found := buildText.FindSubmatch(text); found != nil {
		h.Lavc = Version{IsKnown: true, Number: number(found[1])}
	} else if found := longText.FindSubmatch(text); found != nil {
		h.Lavc = Version{IsKnown: true, Number: number(found[1])}
	} else if found := lavcText.FindSubmatch(text); found != nil {
		h.Lavc = Version{IsKnown: true, Number: number(found[1])&0xFF<<16 | number(found[2])&0xFF<<8 | number(found[3])&0xFF}
	} else if string(text) == "ffmpeg" {
		h.Lavc = Version{IsKnown: true, Number: firstBuild}
	}
	if found := xvidText.FindSubmatch(text); found != nil {
		h.Xvid = Version{IsKnown: true, Number: number(found[1])}
	}
}

// SetEncoder finds the encoder from the code of the codec, if the stream does not have a text of the encoder.
func (h *Headers) SetEncoder() {
	if !h.Xvid.IsKnown && !h.DivX.IsKnown && !h.Lavc.IsKnown {
		switch h.Tag {
		case "XVID", "XVIX", "RMP4", "ZMP4", "SIPP":
			h.Xvid = Version{IsKnown: true}
		case "DIVX":
			if h.ObjectType == 0 && !h.HasControl {
				h.DivX = Version{IsKnown: true, Number: 400, Build: -1}
			}
		}
	}
	if h.Xvid.IsKnown {
		h.DivX = Version{}
	}
}

// fixDelay changes LowDelay for the first picture of old encoders, which do not write this information. It tells if this
// was necessary.
func (h *Headers) fixDelay() bool {
	isOld := h.ObjectType == 0 && !h.HasControl && !h.DivX.IsKnown
	h.LowDelay = h.LowDelay || isOld
	return isOld
}
