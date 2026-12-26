// Configuration record of VP9
// Copyright (c) 2016 Google Inc.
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

// Ported to Go from libavformat/vpcc.c in FFmpeg 9.1.

package isom

import (
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// VP9Features contains the properties of a VP9 stream in the box vpcC.
type VP9Features struct {
	Profile, Level int
	BitDepth       int
	Chroma         int // The number of the chroma format.
	FullRange      bool
}

// These are the values of [VP9Features.Chroma].
const (
	vp9ChromaLeft = iota // 4:2:0 with samples between two rows.
	vp9ChromaTopLeft
	vp9Chroma422
	vp9Chroma444
)

// vp9Levels gives the largest number of luma samples in a second and in a picture for each level.
var vp9Levels = []struct {
	level         int
	rate, picture int64
}{
	{10, 829440, 36864}, {11, 2764800, 73728}, {20, 4608000, 122880}, {21, 9216000, 245760}, {30, 20736000, 552960},
	{31, 36864000, 983040}, {40, 83558400, 2228224}, {41, 160432128, 2228224}, {50, 311951360, 8912896},
	{51, 588251136, 8912896}, {52, 1176502272, 8912896}, {60, 1176502272, 35651584}, {61, 2353004544, 35651584},
	{62, 4706009088, 35651584},
}

// vp9Level finds the lowest level that permits a stream. The result is zero if there is none.
//
// Parameters:
//   - stream: the format of the stream.
//   - frameRate: the frame rate, or zero if it is not known.
func vp9Level(stream *avcodec.Parameters, frameRate avutil.Rational) int {
	picture, rate := int64(stream.Width)*int64(stream.Height), int64(0)
	if picture <= 0 || picture > math.MaxInt32 {
		return 0
	}
	if frameRate.Den != 0 {
		rate = picture * int64(frameRate.Num) / int64(frameRate.Den)
	}
	for _, l := range vp9Levels {
		if rate <= l.rate && picture <= l.picture {
			return l.level
		}
	}
	return 0
}

// FindVP9Features finds the properties of a VP9 stream.
//
// Parameters:
//   - stream: the format of the stream.
//   - frame: the first frame, or nil. The function reads it if the stream does not give the profile.
//   - frameRate: the frame rate, or zero if it is not known.
func FindVP9Features(stream *avcodec.Parameters, frame []byte, frameRate avutil.Rational) (f VP9Features, err error) {
	d := stream.PixelFormat.Descriptor()
	if stream.PixelFormat == avutil.PixelNone {
		return f, fmt.Errorf("unsupported pixel format %s", stream.PixelFormat)
	}
	switch [2]int{d.ChromaShiftX, d.ChromaShiftY} {
	case [2]int{1, 1}:
		f.Chroma = vp9ChromaTopLeft
		if stream.Color.Location == avutil.ChromaLeft {
			f.Chroma = vp9ChromaLeft
		}
	case [2]int{1, 0}:
		f.Chroma = vp9Chroma422
	case [2]int{0, 0}:
		f.Chroma = vp9Chroma444
	default:
		return f, fmt.Errorf("unsupported pixel format %s", stream.PixelFormat)
	}
	const unknown = -99 // The value in FFmpeg. A file gets its last 8 bits.
	f.Profile, f.BitDepth = stream.Profile.Or(unknown), int(d.Component[0].Depth)
	f.Level = stream.Level.Or(vp9Level(stream, frameRate))
	f.FullRange = stream.Color.Range == avutil.RangeFull
	if len(frame) > 0 && f.Profile == unknown {
		f.parse(frame)
	}
	if f.Profile == unknown && f.BitDepth != 0 {
		f.Profile = 0
		if f.Chroma > vp9ChromaTopLeft {
			f.Profile = 1
		}
		if f.BitDepth != 8 {
			f.Profile += 2
		}
	}
	return f, nil
}

// parse reads the profile and the bit depth from a frame.
//
// Parameters:
//   - frame: the frame.
func (f *VP9Features) parse(frame []byte) {
	const marker, sync = 2, 0x498342
	r := bitio.NewReader(frame)
	if r.Bits(2) != marker {
		return
	}
	f.Profile = int(r.Bit() | r.Bit()<<1)
	if f.Profile == 3 {
		f.Profile += int(r.Bit())
	}
	if r.Flag() { // The frame only shows a different frame again.
		return
	}
	isKey, invisible := !r.Flag(), !r.Flag()
	r.Skip(1)
	intraOnly := isKey || invisible && r.Flag()
	if !intraOnly || r.Bits(24) != sync {
		return
	}
	f.BitDepth = 8
	if f.Profile > 1 {
		f.BitDepth = 10 + int(r.Bit())*2
	}
}

// AppendVP9 adds the configuration record vpcC of a VP9 stream to a slice. The slice stays as it is if the format is not
// possible.
//
// Parameters:
//   - dst: the function appends the record to this slice.
//   - stream: the format of the stream.
//   - frame: refer to [FindVP9Features].
func AppendVP9(dst []byte, stream *avcodec.Parameters, frame []byte) ([]byte, error) {
	f, err := FindVP9Features(stream, frame, avutil.Rational{})
	if err != nil {
		return dst, err
	}
	fullRange := 0
	if f.FullRange {
		fullRange = 1
	}
	c := &stream.Color
	return append(dst,
		1, 0, 0, 0, // The version and the flags.
		byte(f.Profile), byte(f.Level), byte(f.BitDepth<<4|f.Chroma<<1|fullRange),
		byte(avutil.ColorCode(c.Primaries)), byte(avutil.ColorCode(c.Transfer)), byte(avutil.ColorCode(c.Space)),
		0, 0, // The size of the data for the decoder. VP9 has no such data.
	), nil
}
