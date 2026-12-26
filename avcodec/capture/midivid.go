// MidiVid Archive decoder
// Copyright (c) 2019 Paul B Mahol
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

// Ported to Go from libavcodec/mvha.c in FFmpeg 9.1.

package capture

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/losslessvideo"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/inflate"
)

// midiVid decodes the MidiVid Archive Codec. All pictures are independent.
type midiVid struct {
	picture.Base
	stream inflate.Decoder
}

// openMidiVid makes the decoder of a stream.
//
// Parameters:
//   - stream: the format of the stream.
func openMidiVid(stream *avcodec.Parameters, _ *avutil.Options) (picture.Reader, error) {
	d := &midiVid{Base: picture.NewBase(stream)}
	d.Stream.PixelFormat = avutil.PixelFormatYUV422P
	return d, nil
}

// ReadPicture implements [picture.Reader].
func (d *midiVid) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	r := bitio.NewBytes(packet.Data)
	kind, size := string(r.Next(4)), int(r.Little32())
	if r.Left() == 0 || size < 1 || size >= len(packet.Data) {
		return nil, picture.Invalid("header")
	}
	read := d.readZlib
	switch kind {
	case "VYZL":
	case "YFUH":
		read = d.readHuffman
	default:
		return nil, picture.Invalid("type of the picture")
	}
	f, err := d.NewFrame()
	if err != nil {
		return nil, err
	}
	var planes [3]plane
	for i := range planes {
		planes[i] = newPlane(f, i, true)
	}
	if err := read(&planes, r.Rest()); err != nil {
		f.Release()
		return nil, err
	}
	for i := range planes {
		addMidiVid(&planes[i], midiVidWidth(f, i))
	}
	return f, nil
}

// midiVidWidth returns the number of values in a row of a plane.
//
// Parameters:
//   - f: the frame.
//   - number: the number of the plane.
func midiVidWidth(f *avutil.Frame, number int) int {
	if number > 0 {
		return f.Width >> 1
	}
	return f.Width
}

// readZlib reads the differences of a picture that zlib compressed.
//
// Parameters:
//   - planes: get the differences.
//   - src: the data.
func (d *midiVid) readZlib(planes *[3]plane, src []byte) error {
	d.stream.Reset(inflate.Zlib)
	for i := range planes {
		p := &planes[i]
		for y := range p.height {
			_, read, err := d.stream.Continue(p.row(y)[:midiVidWidth(p.frame, i)], src)
			if err != nil {
				return err
			}
			src = src[read:]
		}
	}
	return nil
}

// readHuffman reads the differences of a picture with Huffman codes.
//
// Parameters:
//   - planes: get the differences.
//   - src: the data.
func (d *midiVid) readHuffman(planes *[3]plane, src []byte) error {
	const (
		unused    = 24 // The number of bits before the table.
		shortSize = 3
		longSize  = 12
	)
	r := bitio.NewReader(src)
	r.Skip(unused)
	symbol := byte(r.Bits(8))
	size := int(r.Bits(8)) + 1
	counts, symbols := make([]uint32, 0, 2*size), make([]byte, 0, size)
	for ; len(counts) < size; symbol++ {
		if r.Left() <= shortSize {
			return picture.Invalid("table")
		}
		bits := shortSize
		if r.Flag() {
			bits = longSize
		}
		if count := r.Bits(bits); count > 0 {
			counts, symbols = append(counts, count), append(symbols, symbol)
		}
	}
	frame := planes[0].frame
	if r.Left() < frame.Width*frame.Height {
		return picture.Invalid("size of the packet")
	}
	codes, err := newCodes(counts, symbols)
	if err != nil {
		return err
	}
	table := losslessvideo.NewTable[uint8](codes)
	for i := range planes {
		p := &planes[i]
		for y := range p.height {
			row := p.row(y)[:midiVidWidth(frame, i)]
			if r.Left() < len(row) {
				return picture.Invalid("size of the packet")
			}
			for x := table.Read(&r, row); x < len(row); x++ {
				v := r.VLC(codes)
				if v < 0 {
					return picture.Invalid("code")
				}
				row[x] = byte(v)
			}
		}
	}
	return nil
}

// addMidiVid adds the predictions to the differences of a plane.
//
// Parameters:
//   - p: the plane.
//   - width: the number of values in a row.
func addMidiVid(p *plane, width int) {
	if width == 0 {
		return
	}
	above := p.row(0)
	losslessvideo.AddLeft(above[:width], above[:width], 0, allBits)
	for y := 1; y < p.height; y++ {
		row := p.row(y)
		first := above[0] // The values to the left of a row are the first value of the row before it.
		if y == 1 {
			first = row[0] // The encoder uses the difference here.
		}
		n := losslessvideo.Neighbors[uint8]{Left: first, Corner: first}
		losslessvideo.AddMedian(row[:width], above, row[:width], &n, allBits, allBits)
		above = row
	}
}
