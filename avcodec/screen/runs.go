// TechSmith Camtasia and Mandsoft Screen Capture Codec decoders
// Copyright (c) 2004 Konstantin Shishkov
// Copyright (c) 2017 Paul B Mahol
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

// Ported to Go from libavcodec/tscc.c and libavcodec/mscc.c in FFmpeg 9.1.

package screen

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/msrle"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/inflate"
)

// camtasia decodes the codec of the program Camtasia, which is Microsoft RLE in a zlib stream.
type camtasia struct {
	unpacker
	data    []byte
	palette [256]uint32
}

// openCamtasia makes the decoder of a stream.
//
// Parameters:
//   - stream: the format of the stream.
func openCamtasia(stream *avcodec.Parameters, _ *avutil.Options) (picture.Reader, error) {
	u, err := newUnpacker(stream, map[int]avutil.PixelFormat{
		8: avutil.PixelFormatPAL8, 16: avutil.PixelFormatRGB555LE, 24: avutil.PixelFormatBGR24, 32: avutil.PixelFormatBGR0,
	})
	if err != nil {
		return nil, err
	}
	// This is sufficient if each pixel has a code with two bytes, and if there is also space after each pixel.
	size := (stream.Width*u.pixelSize+3*stream.Width+2)*stream.Height + 2
	return &camtasia{unpacker: u, data: make([]byte, size)}, nil
}

// ReadPicture implements [picture.Reader].
func (c *camtasia) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	hasPalette := c.pixelSize == 1
	newPalette := hasPalette && picture.UpdatePalette(&c.palette, packet)
	n, err := c.stream.Whole(c.data, packet.Data)
	if err == inflate.ErrData {
		if !newPalette {
			return nil, nil // The picture does not change.
		}
	} else if err != nil {
		return nil, err
	}
	f, err := c.Previous()
	if err != nil {
		return nil, err
	}
	r := bitio.NewBytes(c.data[:n])
	_ = msrle.Decode(f, 8*c.pixelSize, &r) // As in FFmpeg, the user gets the part before an error.
	if hasPalette {
		copy(picture.Palette(f), c.palette[:])
	}
	return c.Show()
}

// mandsoft decodes the codecs of the programs Mandsoft Screen Capture and Screen Recorder Gold. They also use Microsoft RLE, but a
// packet does not change the picture if its data has an error.
type mandsoft struct {
	unpacker
	data    []byte
	pixels  []byte // The picture, without space between the rows. The last row is the first.
	palette [256]uint32
}

// openMandsoft makes the decoder of a stream.
//
// Parameters:
//   - stream: the format of the stream.
func openMandsoft(stream *avcodec.Parameters, _ *avutil.Options) (picture.Reader, error) {
	u, err := newUnpacker(stream, map[int]avutil.PixelFormat{
		8: avutil.PixelFormatPAL8, 16: avutil.PixelFormatRGB555LE, 24: avutil.PixelFormatBGR24, 32: avutil.PixelFormatBGRA,
	})
	if err != nil {
		return nil, err
	}
	size := (stream.Width*stream.BitsPerCodedSample + 31) / 32 * 4 * stream.Height
	return &mandsoft{unpacker: u, data: make([]byte, 2*size), pixels: make([]byte, size)}, nil
}

// ReadPicture implements [picture.Reader].
func (m *mandsoft) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	src := packet.Data
	if len(src) < 3 {
		return nil, nil
	}
	if m.Stream.ID == "mscc" { // The first byte of the stream is a secret.
		src = append([]byte{src[0] ^ src[2]}, src[3:]...)
	}
	n, err := m.stream.Whole(m.data, src)
	if err != nil {
		return nil, err
	}
	if m.pixelSize == 1 && picture.UpdatePalette(&m.palette, packet) {
		for i := range m.palette {
			m.palette[i] |= picture.Opaque
		}
	}
	r := bitio.NewBytes(m.data[:n])
	if err := m.readRuns(&r); err != nil {
		return nil, err
	}
	f, err := m.NewFrame()
	if err != nil {
		return nil, err
	}
	if m.pixelSize == 1 {
		copy(picture.Palette(f), m.palette[:])
	}
	stride := f.Width * m.pixelSize
	for y := range f.Height {
		copy(flippedRow(f, 0, y, stride), m.pixels[y*stride:])
	}
	return f, nil
}

// readRuns changes the pixels.
//
// Parameters:
//   - r: the data.
func (m *mandsoft) readRuns(r *bitio.Bytes) error {
	const (
		endOfRow     = 0
		endOfPicture = 1
		move         = 2 // All larger values are the number of pixels that are not compressed.
	)
	size := m.pixelSize
	x, y := 0, 0 // The position for the commands. The next pixel can be at a different position.
	at := 0
	seek := func() { at = min((y*m.Stream.Width+x)*size, len(m.pixels)) }
	for r.Left() > 0 {
		run := int(r.Byte())
		count, isRun := run, run != 0
		if !isRun {
			switch count = int(r.Byte()); count {
			case endOfRow:
				x, y = 0, y+1
				seek()
				continue
			case endOfPicture:
				return nil
			case move:
				x += int(r.Byte())
				y += int(r.Byte())
				seek()
				continue
			}
		}
		if len(m.pixels)-at < count*size {
			return picture.Invalid("number of pixels")
		}
		dst := m.pixels[at:][:count*size]
		if isRun {
			n := r.Read(dst[:size])
			if n < size {
				clear(dst[:size])
			}
			picture.Repeat(dst, dst[:size])
		} else {
			n := r.Read(dst)
			clear(dst[n-n%size:])
			if size == 1 {
				r.Skip(count & 1)
			}
		}
		at += len(dst)
		x += count
	}
	return picture.Invalid("end of the picture")
}
