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

// Package screen decodes the simple codecs of programs that record a screen. Almost all of them compress the changes with zlib.
// Package capture decodes the simple lossless codecs of programs that record games, and of programs that edit video.
package capture

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// allBits is the mask of a sample with 8 bits.
const allBits = 0xff

// gray is the middle of the range of a sample with 8 bits.
const gray = 0x80

func init() {
	for _, c := range []struct {
		name     string
		longName string
		open     func(stream *avcodec.Parameters, options *avutil.Options) (picture.Reader, error)
	}{
		{"fraps", "Fraps", openFraps},
		{"dxtory", "Dxtory", openDxtory},
		{"mszh", "LCL (LossLess Codec Library) MSZH", openLCL},
		{"zlib", "LCL (LossLess Codec Library) ZLIB", openLCL},
		{"zerocodec", "ZeroCodec Lossless Video", openZero},
		{"vble", "VBLE Lossless Codec", openVBLE},
		{"loco", "LOCO", openLOCO},
		{"ylc", "YUY2 Lossless Codec", openYLC},
		{"mvha", "MidiVid Archive Codec", openMidiVid},
		{"sheervideo", "BitJazz SheerVideo", openSheer},
	} {
		picture.Register(avcodec.Descriptor{Name: c.name, LongName: c.longName}, c.open)
	}
}

// plane gives access to the rows of one plane.
type plane struct {
	frame     *avutil.Frame
	number    int
	isFlipped bool // The row with the number zero is the last one of the picture.
	height    int
}

// newPlane returns the access to a plane.
//
// Parameters:
//   - f: the frame.
//   - number: the number of the plane.
//   - isFlipped: true if the first row of the stream is the last one of the picture.
func newPlane(f *avutil.Frame, number int, isFlipped bool) plane {
	return plane{f, number, isFlipped, f.PixelFormat.Descriptor().PlaneHeight(number, f.Height)}
}

// row returns one row, with its padding.
//
// Parameters:
//   - y: the number of the row in the stream.
func (p *plane) row(y int) []byte {
	if p.isFlipped {
		y = p.height - 1 - y
	}
	return picture.Row(p.frame, p.number, y)
}
