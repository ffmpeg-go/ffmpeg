// Demuxers for binary text screens
// Copyright (c) 2010 Peter Ross <pross@xvid.org>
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

// Ported to Go from libavformat/bintext.c and libavformat/sauce.c in FFmpeg 9.1.

package textscreen

import (
	"bytes"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// binaryText is the codec for a screen without compression.
const binaryText avcodec.ID = "bintext"

const (
	paletteSize = 48   // The number of bytes in a palette with 16 colors.
	fontSize    = 4096 // The number of bytes in a font with 256 characters.
)

// These are the flags in the second byte of the extradata.
const (
	hasPalette   = 1 << 0
	hasFont      = 1 << 1
	isCompressed = 1 << 2
	hasLargeFont = 1 << 4 // The font has 512 characters.
)

func init() {
	register := func(d avformat.DemuxerDescriptor, open func(d *screen) error) {
		d.Options = []string{"linespeed", "video_size", "framerate"}
		d.Open = func(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
			s := newScreen(in, options, "linespeed", binaryText)
			if s.width == 0 {
				s.stream.Width, s.stream.Height = columns*fontWidth, 25*fontHeight
			}
			if err := open(s); err != nil {
				return nil, err
			}
			return s, nil
		}
		avformat.RegisterDemuxer(&d)
	}
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "bin", LongName: "Binary text"}, ProbeFile: probePlain,
	}, openPlain)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "xbin", LongName: "eXtended BINary text (XBIN)"}, Probe: probeExtended,
	}, openExtended)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "adf", LongName: "Artworx Data Format", Extensions: []string{"adf"}},
	}, openArtworx)
	register(avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: "idf", LongName: "iCE Draw File", Extensions: []string{"idf"}}, Probe: probeDraw,
	}, openDraw)
}

// recordMark is the start of the metadata record of the program EFI.
const recordMark = "\x1A\x1B[0;30;40mNEXT\x00"

// recordSize is the distance from the start of this record to the end of the file.
const recordSize = 256

// guessWidth returns the width of the picture for a number of bytes.
//
// Parameters:
//   - size: the number of bytes.
func guessWidth(size int64) int {
	if size > 4000 {
		return 2 * columns * fontWidth
	}
	return columns * fontWidth
}

func probePlain(name string, start []byte) int {
	size := len(start)
	if size > recordSize && bytes.HasPrefix(start[size-recordSize:], []byte(recordMark)) {
		return avformat.ProbeScoreExtension + 1
	}
	hasSauce := size > 128 && bytes.HasPrefix(start[size-128:], []byte("SAUCE00"))
	isBinary := avformat.HasExtension(name, "bin")
	line := guessWidth(int64(size)) / fontWidth * cell
	switch {
	case hasSauce && isBinary:
		return avformat.ProbeScoreExtension + 1
	case hasSauce:
		return 1
	case isBinary && size > 0 && size%line == 0:
		return avformat.ProbeScoreMax / 2
	}
	return 0
}

func openPlain(d *screen) error {
	d.stream.Extradata = []byte{fontHeight, 0}
	if !d.Seekable() {
		return nil
	}
	d.size = d.Size()
	found, wide := d.readSauce(true)
	if !found {
		d.readRecord()
	}
	if d.width == 0 {
		if !wide {
			d.stream.Width = guessWidth(d.size)
		}
		if d.stream.Width < fontWidth {
			return fmt.Errorf("the width of the screen is zero: %w", avutil.ErrInvalidData)
		}
		d.setHeight()
	}
	return d.SeekTo(0)
}

// readRecord reads the metadata of the program EFI at the end of the file, if there is any.
func (d *screen) readRecord() {
	start := d.Size() - recordSize
	if start < 0 {
		return
	}
	d.SeekTo(start)
	if mark, err := d.Bytes(int64(len(recordMark))); err != nil || string(mark) != recordMark || d.Byte() != 1 {
		return
	}
	d.size -= recordSize
	d.readFields(false, field{"filename", 12}, field{"author", 20}, field{"publisher", 20}, field{"title", 35})
}

func probeExtended(start []byte) int {
	if len(start) < 10 || string(start[:5]) != "XBIN\x1A" {
		return 0
	}
	width, height := little.Uint16(start[5:]), start[9]
	if width == 0 || width > 2*columns || height == 0 || height > 2*fontHeight {
		return 0
	}
	return avformat.ProbeScoreMax
}

func openExtended(d *screen) error {
	const headerSize = 9 // As in FFmpeg, this does not include 2 bytes of the header.
	d.Skip(5)
	s := d.stream
	s.Width = int(d.Uint16(little)) * fontWidth
	s.Height = int(d.Uint16(little))
	height, flags := d.Byte(), d.Byte()
	s.Height *= int(int8(height))
	size := 0
	if flags&hasPalette != 0 {
		size += paletteSize
	}
	if flags&hasFont != 0 {
		characters := 256
		if flags&hasLargeFont != 0 {
			characters = 512
		}
		size += int(int8(height)) * characters
	}
	if flags&isCompressed != 0 {
		s.ID = "xbin"
	}
	if err := d.readExtradata(height, flags, size); err != nil {
		return err
	}
	start := int64(headerSize + len(s.Extradata))
	if !d.Seekable() || d.Size() < start {
		return nil
	}
	d.size = d.Size() - start
	d.readSauce(false)
	return d.SeekTo(start)
}

// readExtradata makes the extradata for the decoder.
//
// Parameters:
//   - height: the height of a character.
//   - flags: the parts of the extradata.
//   - size: the number of bytes to read from the file.
func (d *screen) readExtradata(height, flags byte, size int) error {
	data, err := d.Bytes(int64(size))
	if err != nil {
		return fmt.Errorf("the palette or the font is not complete: %w", avutil.ErrInvalidData)
	}
	d.stream.Extradata = append([]byte{height, flags}, data...)
	return nil
}

func openArtworx(d *screen) error {
	const start, fileColors, half = 1 + 192 + fontSize, 192, paletteSize / 2
	if d.Byte() != 1 {
		return fmt.Errorf("the version of the file is not 1: %w", avutil.ErrInvalidData)
	}
	// The file has the palette of a graphics card with 64 colors. The first and the last 8 are those of the text.
	if err := d.readExtradata(fontHeight, hasPalette|hasFont, fileColors+fontSize); err != nil {
		return err
	}
	data := d.stream.Extradata
	d.stream.Extradata = append(data[:cell+half:cell+half], data[cell+fileColors-half:]...)
	if !d.Seekable() || d.Size() < start {
		return nil
	}
	d.size = d.Size() - start
	d.stream.Width = columns * fontWidth
	return d.finish(start)
}

// finish reads the metadata, calculates the size of the picture, and goes to the start of the data.
//
// Parameters:
//   - start: the position of the data.
func (d *screen) finish(start int64) error {
	d.readSauce(true)
	if d.stream.Width < fontWidth {
		return fmt.Errorf("the width of the screen is zero: %w", avutil.ErrInvalidData)
	}
	if d.width == 0 {
		d.setHeight()
	}
	return d.SeekTo(start)
}

// drawMark is the start of the files of iCE Draw: the version, and the corners of a screen with 80 columns and 22 lines.
const drawMark = "\x041.4\x00\x00\x00\x00\x4F\x00\x15\x00"

func probeDraw(start []byte) int {
	if bytes.HasPrefix(start, []byte(drawMark)) {
		return avformat.ProbeScoreMax
	}
	return 0
}

func openDraw(d *screen) error {
	if !d.Seekable() {
		return fmt.Errorf("the font is at the end of the file, and the input is not seekable: %w", avutil.ErrInvalidData)
	}
	d.stream.ID = "idf"
	if d.size = d.Size() - int64(len(drawMark)) - fontSize - paletteSize; d.size < 0 {
		return fmt.Errorf("the file is too short: %w", avutil.ErrInvalidData)
	}
	d.SeekTo(d.size + int64(len(drawMark)))
	// In the file, the font is before the palette.
	if err := d.readExtradata(fontHeight, hasPalette|hasFont, fontSize+paletteSize); err != nil {
		return err
	}
	data := d.stream.Extradata[cell:]
	d.stream.Extradata = append(append([]byte{fontHeight, hasPalette | hasFont}, data[fontSize:]...), data[:fontSize]...)
	return d.finish(int64(len(drawMark)))
}
