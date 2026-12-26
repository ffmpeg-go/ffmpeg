// ZeroCodec decoder
// Copyright (c) 2012, Derek Buitenhuis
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

// Ported to Go from libavcodec/zerocodec.c in FFmpeg 9.1.

package capture

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/inflate"
)

// zero decodes ZeroCodec. A byte with the value zero is the same as in the previous picture.
type zero struct {
	picture.Kept
	stream inflate.Decoder
	data   []byte
}

// openZero makes the decoder of a stream.
//
// Parameters:
//   - stream: the format of the stream.
func openZero(stream *avcodec.Parameters, _ *avutil.Options) (picture.Reader, error) {
	d := &zero{Kept: picture.NewKept(stream), data: make([]byte, 2*stream.Width*stream.Height)}
	d.Stream.PixelFormat = avutil.PixelFormatUYVY422
	return d, nil
}

// ReadPicture implements [picture.Reader].
func (d *zero) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	if !packet.Key && d.IsEmpty() {
		return nil, picture.Invalid("first picture")
	}
	// FFmpeg decompresses each row separately. This is important only for a stream that ends too early.
	src, size := packet.Data, 2*d.Stream.Width
	d.stream.Reset(inflate.Zlib)
	for y := range d.Stream.Height {
		row := d.data[y*size:][:size]
		written, read, err := d.stream.Continue(row, src)
		if err != nil {
			return nil, err
		}
		clear(row[written:])
		src = src[read:]
	}
	f, err := d.Previous()
	if err != nil {
		return nil, err
	}
	f.Key, f.Picture = packet.Key, avutil.PictureP
	if packet.Key {
		f.Picture = avutil.PictureI
		copyRows(f, d.data, size, true)
		return d.Show()
	}
	dst := newPlane(f, 0, true)
	for y := range f.Height {
		row := dst.row(y)[:size]
		for x, v := range d.data[y*size:][:size] {
			if v != 0 {
				row[x] = v
			}
		}
	}
	return d.Show()
}
