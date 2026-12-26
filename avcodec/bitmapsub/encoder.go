// The parts that the encoders for image subtitles share
// Copyright (c) 2001, 2002, 2003 Fabrice Bellard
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

// Ported to Go from fftools/ffmpeg_enc.c and libavutil/colorspace.h in FFmpeg 9.1.

package bitmapsub

import (
	"errors"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/ass"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// largestPacket is the largest size of a packet.
const largestPacket = 1 << 20

// These are the errors of the encoders.
var (
	errOnlyImages = errors.New("the encoder supports only subtitles that are images")
	errTooLarge   = errors.New("the subtitle is too large for a packet")
	errNoImage    = errors.New("the subtitle has no image")
)

// packetWriter makes the packets of one codec.
type packetWriter interface {
	// write encodes a subtitle.
	//
	// Parameters:
	//   - s: the subtitle. It starts at zero and has one image or more.
	//   - start: the time of the subtitle in microseconds.
	write(s *avutil.Subtitle, start int64) ([]byte, error)
}

// imageEncoder connects a [packetWriter] to the interface of the encoders.
type imageEncoder struct {
	ass.Format
	packetWriter
}

// registerEncoder adds an encoder.
//
// Parameters:
//   - name, longName: the names of the encoder.
//   - id: the codec.
//   - create: makes the part that is different for each codec. It can change the format of the stream.
//   - options: the names of the options.
func registerEncoder(name, longName string, id avcodec.ID,
	create func(stream *avcodec.Parameters, options *avutil.Options) (packetWriter, error), options ...string) {
	avcodec.RegisterEncoder(&avcodec.EncoderDescriptor{
		Descriptor: avcodec.Descriptor{Name: name, LongName: longName, ID: id, Type: avcodec.Subtitle, Options: options},
		New: func(frames *avcodec.Parameters, options *avutil.Options) (avcodec.Encoder, error) {
			e := &imageEncoder{Format: ass.NewFormat(frames, id)}
			var err error
			if e.packetWriter, err = create(&e.Stream, options); err != nil {
				return nil, err
			}
			return e, nil
		},
	})
}

// Encode implements [avcodec.Encoder].
func (e *imageEncoder) Encode(f *avutil.Frame, emit func(*avcodec.Packet) error) error {
	if f == nil {
		return nil
	}
	if len(f.Subtitle.Regions) == 0 {
		return errNoImage
	}
	for _, r := range f.Subtitle.Regions {
		if r.Pixels == nil {
			return errOnlyImages
		}
	}
	s := *f.Subtitle
	s.Start, s.End = 0, s.End-s.Start
	data, err := e.write(&s, f.PTS+int64(f.Subtitle.Start)*1000)
	if err != nil {
		return err
	}
	if len(data) > largestPacket {
		return errTooLarge
	}
	return emit(ass.NewPacket(f, data))
}

// colorAt returns a color of a palette. It is transparent if the palette does not have the color.
//
// Parameters:
//   - palette: the palette.
//   - i: the number of the color.
func colorAt(palette []uint32, i int) uint32 {
	if i < len(palette) {
		return palette[i]
	}
	return 0
}

// runAt returns the number of equal pixels at the start of a row.
//
// Parameters:
//   - row: the pixels. It must not be empty.
func runAt(row []byte) int {
	length := 1
	for length < len(row) && row[length] == row[0] {
		length++
	}
	return length
}

// fieldRows returns the even rows or the odd rows of an image.
//
// Parameters:
//   - r: the image.
//   - field: 0 for the even rows, or 1 for the odd rows.
func fieldRows(r *avutil.SubtitleRegion, field int) func(yield func(row []byte) bool) {
	return func(yield func(row []byte) bool) {
		for y := field; y < r.Height; y += 2 {
			if !yield(r.Pixels[y*r.Linesize:][:r.Width]) {
				return
			}
		}
	}
}

// toYCbCr converts a color with the matrix for standard television. The alpha has no effect.
//
// Parameters:
//   - color: the color. Refer to [avutil.SubtitleRegion].
func toYCbCr(color uint32) (y, cb, cr byte) {
	r, g, b := int(color>>16&0xFF), int(color>>8&0xFF), int(color&0xFF)
	// The numbers have 10 bits after the binary point.
	const half = 1 << 9
	y = byte((263*r + 516*g + 100*b + half + 16<<10) >> 10)
	cb = byte((-152*r-298*g+450*b+half-1)>>10 + 128)
	cr = byte((450*r-377*g-73*b+half-1)>>10 + 128)
	return y, cb, cr
}
