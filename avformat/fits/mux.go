// Muxer for FITS pictures
// Copyright (c) 2017 Paras Chadha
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

// Ported to Go from libavformat/fitsenc.c in FFmpeg 9.1.

package fits

import (
	"fmt"
	"strconv"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/fits"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// muxer writes FITS files. The first packet becomes the main picture, and the others become extensions.
type muxer struct {
	*avformat.Writer
	picture *avformat.Stream
	first   bool
	lines   int // The number of lines in the current header.
}

// newMuxer makes the muxer.
//
// Parameters:
//   - out: the output.
//   - options: the private options. There are none.
func newMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	return &muxer{Writer: out.Writer, picture: out.Streams[0], first: true}, options.Err()
}

// WriteHeader implements [avformat.Muxer].
func (m *muxer) WriteHeader() error { return nil }

// WriteTrailer implements [avformat.Muxer].
func (m *muxer) WriteTrailer() error { return nil }

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	var planes, bits int
	switch m.picture.PixelFormat {
	case avutil.PixelFormatGRAY8:
		planes, bits = 1, 8
	case avutil.PixelFormatGRAY16BE:
		planes, bits = 1, 16
	case avutil.PixelFormatGBRP:
		planes, bits = 3, 8
	case avutil.PixelFormatGBRAP:
		planes, bits = 4, 8
	case avutil.PixelFormatGBRP16BE:
		planes, bits = 3, 16
	case avutil.PixelFormatGBRAP16BE:
		planes, bits = 4, 16
	default:
		return fmt.Errorf("the format %s is not possible in a FITS file: %w", m.picture.PixelFormat, avutil.ErrUnsupported)
	}
	m.writeImageHeader(planes, bits)
	m.Write(p.Data)
	return m.Err()
}

// writeImageHeader writes the header before the data of a picture.
//
// Parameters:
//   - planes: the number of colors, with the alpha channel.
//   - bits: the number of bits of a value.
func (m *muxer) writeImageHeader(planes, bits int) {
	m.lines = 0
	if m.first {
		m.line(fmt.Sprintf("SIMPLE  = %20s", "T"))
	} else {
		m.line("XTENSION= 'IMAGE   '")
	}
	m.number("BITPIX", bits)
	axes := []int{m.picture.Width, m.picture.Height, planes}
	if planes == 1 {
		axes = axes[:2]
	}
	m.number("NAXIS", len(axes))
	for i, size := range axes {
		m.number("NAXIS"+strconv.Itoa(i+1), size)
	}
	if !m.first {
		m.number("PCOUNT", 0)
		m.number("GCOUNT", 1)
	}
	m.first = false
	m.number("DATAMIN", 0)
	m.number("DATAMAX", 1<<bits-1)
	if bits == 16 {
		m.number("BZERO", 1<<15) // The values in the file have a sign.
	}
	if planes > 1 {
		m.line("CTYPE3  = 'RGB     '")
	}
	m.line("END")
	for m.lines%(fits.BlockSize/fits.LineSize) != 0 {
		m.line("")
	}
}

// number writes a line with a number.
//
// Parameters:
//   - keyword: the name of the property.
//   - value: the number.
func (m *muxer) number(keyword string, value int) { m.line(fmt.Sprintf("%-8s= %d", keyword, value)) }

// line writes a line of the header.
//
// Parameters:
//   - text: the text of the line.
func (m *muxer) line(text string) {
	m.Printf("%-*s", fits.LineSize, text)
	m.lines++
}
