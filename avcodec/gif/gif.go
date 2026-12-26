// GIF decoder
// Copyright (c) 2003 Fabrice Bellard
// Copyright (c) 2006 Baptiste Coudurier
// Copyright (c) 2012 Vitaliy E Sugrobov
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

// Ported to Go from libavcodec/gifdec.c in FFmpeg 9.1.

// Package gif decodes animated and still GIF files.
//
// Each image changes a part of the previous picture, thus the decoder keeps this picture.
package gif

import (
	"bytes"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/lzw"
)

func init() {
	picture.Register(avcodec.Descriptor{Name: "gif", LongName: "GIF (Graphics Interchange Format)", Options: []string{"trans_color"}}, open)
}

// transparentWhite is the usual color of the transparent pixels. White is better than black if the program ignores the alpha
// value.
const transparentWhite = 0x00FFFFFF

// These are the bytes that start a block.
const (
	blockImage     = 0x2C
	blockExtension = 0x21
	blockTrailer   = 0x3B

	controlExtension = 0xF9
)

// disposal tells what happens to the area of an image before the next image.
type disposal int

// These are the values of [disposal].
const (
	keep disposal = iota
	keepAlso
	toBackground
	toPrevious
)

// noColor is the number of the transparent color if there is none.
const noColor = -1

// rectangle is a part of the picture.
type rectangle struct{ left, top, width, height int }

// each calls a function for each row of the rectangle.
//
// Parameters:
//   - f: the picture.
//   - do: gets the pixels.
func (r rectangle) each(f *avutil.Frame, do func(row []uint32)) {
	for y := range r.height {
		do(avutil.View[uint32](picture.Row(f, 0, r.top+y))[r.left:][:r.width])
	}
}

// fill gives all pixels of a row the same color.
//
// Parameters:
//   - row: the pixels.
//   - color: the color.
func fill(row []uint32, color uint32) {
	for x := range row {
		row[x] = color
	}
}

// decoder decodes one stream.
type decoder struct {
	picture.Kept
	replacement uint32 // The color of the transparent pixels.
	started     bool   // There was a key picture without an error.

	hasPalette bool // The file has a palette for all images.
	palette    [256]uint32
	local      [256]uint32 // The palette of one image.
	background uint32

	transparent int      // The number of the transparent color in the next image, or noColor.
	disposal    disposal // This is for the next image.

	// This is the disposal of the previous image, its area, and what the area gets.
	before     disposal
	area       rectangle
	areaColor  uint32
	areaPixels []uint32

	lzw  lzw.Decoder
	line []byte // The numbers of the colors in one row.
}

// open makes a decoder. Refer to [picture.Register].
func open(stream *avcodec.Parameters, options *avutil.Options) (picture.Reader, error) {
	d := &decoder{Kept: picture.NewKept(stream), replacement: uint32(options.Int("trans_color", transparentWhite, 0, math.MaxUint32)), transparent: noColor}
	d.Stream.PixelFormat = avutil.PixelFormatBGRA
	return d, nil
}

// ReadPicture implements [picture.Reader].
func (d *decoder) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	r := bitio.NewBytes(packet.Data)
	key := bytes.HasPrefix(packet.Data, []byte("GIF87a")) || bytes.HasPrefix(packet.Data, []byte("GIF89a"))
	if key {
		d.started, d.before = false, keep
		if err := d.readHeader(&r); err != nil {
			return nil, err
		}
		d.Close()
	} else if !d.started {
		return nil, picture.Invalid("start of the stream")
	}
	f, err := d.Previous()
	if err != nil {
		return nil, err
	}
	if found, err := d.readBlocks(&r, f, key); err != nil || !found {
		return nil, err
	}
	d.started = true
	shown, err := d.Show()
	shown.Key, shown.Picture = key, avutil.PictureP
	if key {
		shown.Picture = avutil.PictureI
	}
	return shown, err
}

// readHeader reads the header of the file.
//
// Parameters:
//   - r: the packet.
func (d *decoder) readHeader(r *bitio.Bytes) error {
	const headerSize = 13
	if r.Left() < headerSize {
		return picture.Invalid("size of the header")
	}
	r.Skip(6)
	d.transparent = noColor
	width, height, flags, background, aspect := int(r.Little16()), int(r.Little16()), r.Byte(), r.Byte(), r.Byte()
	if aspect != 0 {
		d.Stream.SampleAspect = avutil.Rational{Num: int(aspect) + 15, Den: 64}
	}
	if d.hasPalette = flags&0x80 != 0; d.hasPalette {
		if err := readPalette(r, d.palette[:2<<(flags&7)]); err != nil {
			return err
		}
		d.background = d.palette[background]
	}
	return d.SetSize(width, height)
}

// readPalette reads colors.
//
// Parameters:
//   - r: the packet.
//   - palette: the colors.
func readPalette(r *bitio.Bytes, palette []uint32) error {
	if r.Left() < 3*len(palette) {
		return picture.Invalid("size of the palette")
	}
	for i := range palette {
		palette[i] = picture.Opaque | r.Big24()
	}
	return nil
}

// readBlocks reads the blocks until the end of the first image. The result found is false if there is no image.
//
// Parameters:
//   - r: the packet.
//   - f: the previous picture.
//   - key: the picture does not depend on the previous picture.
func (d *decoder) readBlocks(r *bitio.Bytes, f *avutil.Frame, key bool) (found bool, err error) {
	for r.Left() > 0 {
		switch r.Byte() {
		case blockImage:
			return true, d.readImage(r, f, key)
		case blockExtension:
			if err := d.readExtension(r); err != nil {
				return false, err
			}
		case blockTrailer:
			return false, nil
		default:
			return false, picture.Invalid("type of a block")
		}
	}
	return false, nil
}

// readExtension reads the information about the next image. It ignores all other extensions.
//
// Parameters:
//   - r: the packet.
func (d *decoder) readExtension(r *bitio.Bytes) error {
	if r.Left() < 2 {
		return picture.Invalid("size of an extension")
	}
	label, size := r.Byte(), int(r.Byte())
	if label == controlExtension && size == 4 {
		if r.Left() < size+1 {
			return picture.Invalid("size of an extension")
		}
		flags := r.Byte()
		r.Skip(2) // The time to show the image.
		d.transparent = noColor
		if color := int(r.Byte()); flags&1 != 0 {
			d.transparent = color
		}
		if d.disposal = disposal(flags >> 2 & 7); d.disposal > toPrevious {
			d.disposal = keep
		}
		size = int(r.Byte())
	}
	for size != 0 {
		if r.Left() < size+1 {
			return picture.Invalid("size of an extension")
		}
		r.Skip(size)
		size = int(r.Byte())
	}
	return nil
}

// readImage reads an image and puts it in the picture.
//
// Parameters:
//   - r: the packet.
//   - f: the previous picture.
//   - key: the picture does not depend on the previous picture.
func (d *decoder) readImage(r *bitio.Bytes, f *avutil.Frame, key bool) error {
	if r.Left() < 9 {
		return picture.Invalid("size of the header of an image")
	}
	area := rectangle{int(r.Little16()), int(r.Little16()), int(r.Little16()), int(r.Little16())}
	flags := r.Byte()
	palette := &d.palette
	if flags&0x80 != 0 {
		palette = &d.local
		if err := readPalette(r, palette[:2<<(flags&7)]); err != nil {
			return err
		}
	} else if !d.hasPalette {
		return picture.Invalid("image without a palette")
	}
	if key {
		color := d.replacement
		if d.transparent == noColor && d.hasPalette {
			color = d.background
		}
		rectangle{0, 0, f.Width, f.Height}.each(f, func(row []uint32) { fill(row, color) })
	}

	// Remove the parts of the image that are not in the picture.
	if area.width == 0 || area.width > f.Width {
		area.width = f.Width
	}
	if area.height == 0 || area.height > f.Height {
		area.height = f.Height
	}
	if area.left >= f.Width || area.top >= f.Height {
		return picture.Invalid("position of an image")
	}
	width := area.width // The compressed data has the full rows.
	area.width, area.height = min(width, f.Width-area.left), min(area.height, f.Height-area.top)

	d.dispose(f, area)
	if r.Left() < 2 {
		return picture.Invalid("size of an image")
	}
	size := int(r.Byte())
	if err := d.lzw.Reset(size, r.Rest(), false); err != nil {
		return err
	}
	if len(d.line) < width {
		d.line = make([]byte, width)
	}
	d.readRows(f, area, palette, d.line[:width], flags&0x40 != 0)
	r.Skip(d.lzw.Finish())
	d.transparent, d.disposal = noColor, keep
	return nil
}

// dispose does the disposal of the previous image, and prepares the disposal of the current image.
//
// Parameters:
//   - f: the picture.
//   - area: the area of the current image.
func (d *decoder) dispose(f *avutil.Frame, area rectangle) {
	switch d.before {
	case toBackground:
		d.area.each(f, func(row []uint32) { fill(row, d.areaColor) })
	case toPrevious:
		saved := d.areaPixels
		d.area.each(f, func(row []uint32) { saved = saved[copy(row, saved):] })
	}
	if d.before = d.disposal; d.before == keep {
		return
	}
	d.area = area
	switch d.before {
	case toBackground:
		if d.areaColor = d.background; d.transparent != noColor {
			d.areaColor = d.replacement
		}
	case toPrevious:
		d.areaPixels = d.areaPixels[:0]
		area.each(f, func(row []uint32) { d.areaPixels = append(d.areaPixels, row...) })
	}
}

// readRows decompresses the pixels. After an error in the data, the other rows do not change.
//
// Parameters:
//   - f: the picture.
//   - area: the area of the image.
//   - palette: the colors.
//   - line: the memory for one row of the data. It can be longer than the row of the image.
//   - interlaced: the rows are in the order of an interlaced file.
func (d *decoder) readRows(f *avutil.Frame, area rectangle, palette *[256]uint32, line []byte, interlaced bool) {
	y, step, pass := 0, 1, 0
	if interlaced {
		step = 8
	}
	for range area.height {
		if d.lzw.Read(line) != len(line) {
			return
		}
		row := avutil.View[uint32](picture.Row(f, 0, area.top+y))[area.left:][:area.width]
		for x, color := range line[:len(row)] {
			if int(color) != d.transparent {
				row[x] = palette[color]
			}
		}
		// The passes start at the rows 0, 4, 2 and 1. The distances between their rows are 8, 8, 4 and 2.
		for y += step; interlaced && y >= area.height && pass < 3; pass++ {
			y, step = 4>>pass, 8>>pass
		}
	}
}
