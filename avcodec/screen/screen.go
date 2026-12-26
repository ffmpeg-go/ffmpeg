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
package screen

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/inflate"
)

// opener makes the decoder of a stream.
type opener func(stream *avcodec.Parameters, _ *avutil.Options) (picture.Reader, error)

func init() {
	for _, c := range []struct {
		name     string
		id       avcodec.ID // It is empty if it is the same as the name.
		longName string
		open     opener
	}{
		{"zmbv", "", "Zip Motion Blocks Video", openZMBV},
		{"camtasia", "tscc", "TechSmith Screen Capture Codec", openCamtasia},
		{"camstudio", "cscd", "CamStudio", openCamStudio},
		{"rscc", "", "innoHeim/Rsupport Screen Capture Codec", openRsupport},
		{"screenpresso", "", "Screenpresso", openScreenpresso},
		{"mscc", "", "Mandsoft Screen Capture Codec", openMandsoft},
		{"srgc", "", "Screen Recorder Gold Codec", openMandsoft},
		{"wcmv", "", "WinCAM Motion Video", openWinCAM},
		{"flashsv", "", "Flash Screen Video v1", openFlash},
		{"flashsv2", "", "Flash Screen Video v2", openFlash},
	} {
		picture.Register(avcodec.Descriptor{Name: c.name, ID: c.id, LongName: c.longName}, c.open)
	}
}

// unpacker is the common part of the decoders that change the previous picture and that use zlib.
type unpacker struct {
	picture.Kept
	stream    inflate.Decoder
	pixelSize int // In bytes.
}

// newUnpacker returns the common part of a decoder.
//
// Parameters:
//   - stream: the format of the stream.
//   - formats: the pixel format for each number of bits in a pixel. It is empty if the number of bits is in the packets.
func newUnpacker(stream *avcodec.Parameters, formats map[int]avutil.PixelFormat) (unpacker, error) {
	u := unpacker{Kept: picture.NewKept(stream), pixelSize: stream.BitsPerCodedSample / 8}
	format, found := formats[stream.BitsPerCodedSample]
	if !found && len(formats) > 0 {
		return u, picture.Invalid("number of bits")
	}
	u.Stream.PixelFormat = format
	return u, nil
}

// setKind tells if a picture is independent.
//
// Parameters:
//   - f: the picture.
//   - independent: true if the picture does not use the previous picture.
func setKind(f *avutil.Frame, independent bool) {
	f.Key, f.Picture = independent, avutil.PictureP
	if independent {
		f.Picture = avutil.PictureI
	}
}

// flippedRow returns a part of a row, if the last row of the picture has the number zero.
//
// Parameters:
//   - f: the picture.
//   - x: the position of the part in bytes.
//   - y: the number of the row.
//   - size: the number of bytes.
func flippedRow(f *avutil.Frame, x, y, size int) []byte {
	return picture.Row(f, 0, f.Height-1-y)[x:][:size]
}

// addBytes adds values to bytes.
//
// Parameters:
//   - dst: the bytes.
//   - values: the values. There are not fewer values than bytes.
func addBytes(dst, values []byte) {
	values = values[:len(dst)]
	for i := range dst {
		dst[i] += values[i]
	}
}
