// Subtitles of cable television in North America (SCTE 27)
// Copyright (c) VLC authors and VideoLAN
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

// Ported to Go from modules/codec/scte27.c in VLC 4.0 (development version).

package bitmapsub

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	const id = "scte_27"
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{
		Descriptor: avcodec.Descriptor{Name: id, LongName: "SCTE 27 subtitles", ID: id, Type: avcodec.Subtitle},
		New: func(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
			return &cableDecoder{stream: *stream}, nil
		},
	})
}

// cableDecoder is the decoder for SCTE 27. Each packet contains a section of a table. A message is in one or more sections.
type cableDecoder struct {
	stream  avcodec.Parameters
	message []byte // The parts of a message.
	id      uint16 // The number of the message.
	next    int    // The number of the next part.
	start   int64  // The time of the first part.
}

// Parameters implements [avcodec.Decoder].
func (d *cableDecoder) Parameters() *avcodec.Parameters { return &d.stream }

// Decode implements [avcodec.Decoder].
func (d *cableDecoder) Decode(p *avcodec.Packet, emit func(*avutil.Frame) error) error {
	const (
		table                   = 0xC6
		headerSize, partSize    = 4, 5
		checksumSize            = 4
		hasParts, protocolParts = 0x40, 0x3F
	)
	if p == nil {
		return nil
	}
	if len(p.Data) < headerSize || p.Data[0] != table || p.Data[3]&protocolParts != 0 {
		return invalid("the header of a subtitle")
	}
	end := 3 + int(binary.BigEndian.Uint16(p.Data[1:])&0xFFF) - checksumSize
	if end < headerSize || end > len(p.Data) {
		return invalid("a subtitle table with %d bytes", len(p.Data))
	}
	body := p.Data[headerSize:end]
	if p.Data[3]&hasParts == 0 {
		return d.decodeMessage(body, timeOf(p), emit)
	}

	if len(body) < partSize {
		return invalid("a part of a subtitle with %d bytes", len(body))
	}
	id, last, number := binary.BigEndian.Uint16(body), int(body[2])<<4|int(body[3]>>4), int(body[3]&15)<<8|int(body[4])
	if number == 0 {
		d.message, d.id, d.next, d.start = nil, id, 0, timeOf(p)
	}
	if id != d.id || number != d.next || number > last {
		d.next = -1 // A part is missing. The decoder waits for the next message.
		return nil
	}
	d.message = append(d.message, body[partSize:]...)
	if d.next++; number < last {
		return nil
	}
	d.next = -1
	return d.decodeMessage(d.message, d.start, emit)
}

// decodeMessage decodes one subtitle.
//
// Parameters:
//   - data: the message.
//   - start: the time of the subtitle in microseconds.
//   - emit: the receiver.
func (d *cableDecoder) decodeMessage(data []byte, start int64, emit func(*avutil.Frame) error) error {
	const headerSize, typeBitmap = 12, 1
	if len(data) < headerSize {
		return invalid("a subtitle with %d bytes", len(data))
	}
	size := int(binary.BigEndian.Uint16(data[10:]))
	if size > len(data)-headerSize {
		return invalid("a subtitle image with %d bytes", size)
	}
	if data[8]>>4 != typeBitmap {
		return nil // The standard does not define other types.
	}
	region, err := decodeCableImage(data[headerSize:][:size])
	if err != nil {
		return err
	}
	frames := int64(binary.BigEndian.Uint16(data[8:]) & 0x7FF)
	frameDuration := int64(40000) // In microseconds.
	switch data[3] & 31 {         // The size and the frequency of the video.
	case 0:
		frameDuration = 33367
	case 2, 3:
		frameDuration = 16683
	}
	return emit(newFrame(start, uint32(frames*frameDuration/1000), region))
}

// These are the values of the pixels in an image.
const (
	pixelFrame = iota
	pixelText
	pixelOutline
	pixelShadow
)

// rectangle is a part of the screen. The right column and the bottom row are not in the rectangle.
type rectangle struct{ left, top, right, bottom int }

// readRectangle reads a rectangle.
//
// Parameters:
//   - r: the reader.
func readRectangle(r *bitio.Reader) rectangle {
	// The composite literal reads the numbers from left to right.
	return rectangle{int(r.Bits(12)), int(r.Bits(12)), int(r.Bits(12)), int(r.Bits(12))}
}

// readColor reads a color with 5 bits for each component.
//
// Parameters:
//   - r: the reader.
func readColor(r *bitio.Reader) uint32 {
	y := byte(r.Bits(5) << 3)
	alpha := uint32(0x80)
	if r.Flag() {
		alpha = 0xFF
	}
	cr, cb := byte(r.Bits(5)<<3), byte(r.Bits(5)<<3)
	return alpha<<24 | toRGB(y, cb, cr)
}

// decodeCableImage decodes an image with text, and adds the outline or the shadow of the text.
//
// Parameters:
//   - data: the image.
func decodeCableImage(data []byte) (avutil.SubtitleRegion, error) {
	const (
		styleOutline = 1
		styleShadow  = 2
		styleUnknown = 3
	)
	r := bitio.NewReader(data)
	r.Skip(5)
	hasFrame, style := r.Flag(), r.Bits(2)
	palette := make([]uint32, 4)
	palette[pixelText] = readColor(&r)
	text := readRectangle(&r)
	frame := text
	if hasFrame {
		frame = readRectangle(&r)
		palette[pixelFrame] = readColor(&r)
	}
	if text.left >= text.right || text.top >= text.bottom ||
		frame.left > text.left || frame.top > text.top || frame.right < text.right || frame.bottom < text.bottom {
		return avutil.SubtitleRegion{}, invalid("the position of a subtitle")
	}

	thickness, shadowX, shadowY := 0, 0, 0
	switch style {
	case styleOutline:
		r.Skip(4)
		thickness = int(r.Bits(4))
		palette[pixelOutline] = readColor(&r)
	case styleShadow:
		shadowX, shadowY = int(r.Bits(4)), int(r.Bits(4))
		palette[pixelShadow] = readColor(&r)
	case styleUnknown:
		r.Skip(24)
	}
	r.Skip(16) // The size of the data.

	// The outline and the shadow can be outside the frame.
	marginX, marginY := thickness+shadowX, thickness+shadowY
	frame.left, frame.top = frame.left-marginX, frame.top-marginY
	frame.right, frame.bottom = frame.right+marginX, frame.bottom+marginY
	c := canvas{width: frame.right - frame.left, x: text.left - frame.left, y: text.top - frame.top}
	c.pixels = make([]byte, c.width*(frame.bottom-frame.top))
	runs := readRuns(&r, text.right-text.left, text.bottom-text.top)
	for dy := -thickness; thickness > 0 && dy <= thickness; dy++ {
		dx := 0 // Half of the width of a circle at this row.
		for (dx+1)*(dx+1)+dy*dy <= thickness*thickness {
			dx++
		}
		c.draw(runs, 0, dy, dx, pixelOutline)
	}
	if style == styleShadow {
		c.draw(runs, shadowX, shadowY, 0, pixelShadow)
	}
	c.draw(runs, 0, 0, 0, pixelText)
	return avutil.SubtitleRegion{
		X: frame.left, Y: frame.top, Width: c.width, Height: frame.bottom - frame.top, Linesize: c.width,
		Pixels: c.pixels, Palette: palette,
	}, nil
}

// canvas is the image of a subtitle.
type canvas struct {
	pixels []byte
	width  int
	x, y   int // The position of the text.
}

// draw draws all runs of the text.
//
// Parameters:
//   - runs: the runs.
//   - dx, dy: the distance from the position of the text.
//   - extra: the number of pixels to add at each end of a run.
//   - value: the value of the pixels.
func (c *canvas) draw(runs []run, dx, dy, extra int, value byte) {
	for _, r := range runs {
		start := (c.y+r.y+dy)*c.width + c.x + r.x + dx
		row := c.pixels[start-extra : start+r.length+extra]
		for i := range row {
			row[i] = value
		}
	}
}

// run is a horizontal line of pixels.
type run struct{ x, y, length int }

// readRuns reads the pixels of the text.
//
// Parameters:
//   - r: the reader.
//   - width, height: the size of the text.
func readRuns(r *bitio.Reader, width, height int) (runs []run) {
	size := width * height
	// length reads the number of pixels. Zero is the number that has one bit more.
	length := func(bits int) int {
		if n := int(r.Bits(bits)); n > 0 {
			return n
		}
		return 1 << bits
	}
	for position := 0; position < size && r.Left() > 0; {
		on, off := 0, 0
		switch {
		case r.Flag():
			on, off = length(3), length(5)
		case r.Flag():
			off = length(6)
		case r.Flag():
			on = length(4)
		case r.Bits(2) == 1:
			off = width - position%width // The remaining row is empty.
		}
		for on = min(on, size-position); on > 0; { // A run can continue on the next row.
			n := min(on, width-position%width)
			runs = append(runs, run{position % width, position / width, n})
			position, on = position+n, on-n
		}
		position += off
	}
	return runs
}
