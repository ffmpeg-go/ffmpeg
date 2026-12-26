// Parsers for pictures
// Copyright (c) 2021-2022 Paul B Mahol, 2026 Lynne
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

// Ported to Go from the parsers for pictures in libavcodec in FFmpeg 9.1. Each file names its source.

// Package pictureparse contains the parsers that find the pictures in a stream of picture files, one after the other.
package pictureparse

import (
	"encoding/binary"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	// add registers the parser for the codec with the same name.
	add := func(name string, usual description, newFinder func() finder, codecs ...avcodec.ID) {
		if codecs == nil {
			codecs = []avcodec.ID{avcodec.ID(name)}
		}
		avcodec.RegisterParser(&avcodec.ParserDescriptor{
			Name: name, Codecs: codecs, New: func() avcodec.FrameParser { return &parser{description: usual, finder: newFinder()} },
		})
	}
	picture := description{picture: avutil.PictureI, key: avcodec.KeyYes, duration: 1}
	unknown := description{picture: avutil.PictureUnknown}
	usual := description{picture: avutil.PictureI}

	add("bmp", usual, newBMP)
	add("webp", usual, newWebP)
	add("png", unknown, func() finder { return &png{} })
	add("dpx", usual, func() finder { return &dpx{} })
	add("gif", description{picture: avutil.PictureI, usesFull: true}, func() finder { return &gif{} })
	add("pnm", usual, func() finder { return &pnm{} }, "pgm", "pgmyuv", "ppm", "pbm", "pam", "pfm", "phm")
	add("jpeg2000", description{picture: avutil.PictureI, usesFull: true}, func() finder { return &jpeg2000{} })
	add("jpegxl", usual, func() finder { return &jpegXL{} }, "jpegxl", "jpegxl_anim")
	add("xbm", picture, func() finder { return &xbm{count: 1} })
	add("cri", picture, func() finder { return &cri{} })
	unknown.duration, unknown.usesFull = 1, true
	add("qoi", unknown, func() finder { return qoi{} })
	picture.usesFull = true
	add("hdr", picture, func() finder { return hdr{} })
	add("xwd", picture, func() finder { return &xwd{} })
	picture.duration, picture.usesFull = 0, false
	add("rw2", picture, func() finder { return rw2{} })
}

// description contains the properties of all pictures in a format.
type description struct {
	picture  avutil.PictureType
	key      avcodec.KeyState
	duration int
	usesFull bool // The parser does not examine a packet if the caller says that it is a full picture.
}

// input contains the parameters of one call of a parser.
type input struct {
	*avcodec.Combiner
	parser *avcodec.Parser
	stream *avcodec.Parameters
	data   []byte // The bytes after those of the last call.
}

// finder finds the end of a picture.
type finder interface {
	// findEnd returns the position of the end of the picture in the data, or [avcodec.NotFound].
	findEnd(in *input) int
}

// resetter is a [finder] that has more work to do after a picture is complete.
type resetter interface {
	// reset gets the result of findEnd.
	reset(in *input, next int)
}

// parser is the part that is the same for all formats.
type parser struct {
	description
	finder
	combiner avcodec.Combiner
}

// Parse implements [avcodec.FrameParser].
func (p *parser) Parse(info *avcodec.Parser, stream *avcodec.Parameters, data []byte) ([]byte, int) {
	info.Picture, info.Key, info.Duration = p.picture, p.key, p.duration
	in := &input{&p.combiner, info, stream, data}
	frame, next := data, len(data)
	if !p.usesFull || !info.Complete {
		next = p.findEnd(in)
		complete := false
		if frame, complete = p.combiner.Combine(next, data); !complete {
			return nil, len(data)
		}
	}
	if r, ok := p.finder.(resetter); ok {
		r.reset(in, next)
	}
	return frame, next
}

// find examines the last 8 bytes at each position until a function returns true.
//
// Parameters:
//   - found: the function. Its parameters are the bytes and the position after them.
//
// The result is false if the function does not return true.
func (in *input) find(found func(last uint64, position int) bool) bool {
	state := in.State64
	defer func() { in.State64 = state }()
	for i, b := range in.data {
		if state = state<<8 | uint64(b); found(state, i+1) {
			return true
		}
	}
	return false
}

// qoi finds the 8 bytes at the end of a QOI picture. The source is qoi_parser.c.
type qoi struct{}

// findEnd implements [finder].
func (qoi) findEnd(in *input) int {
	next := avcodec.NotFound
	in.find(func(last uint64, position int) bool {
		if last == 1 {
			next = position
		}
		return last == 1
	})
	return next
}

// hdr finds the first line of the next Radiance picture. The source is hdr_parser.c.
type hdr struct{}

// findEnd implements [finder].
func (hdr) findEnd(in *input) int {
	const before = 11 // The size of the first line.
	next, buffered := avcodec.NotFound, in.Buffered()
	in.find(func(last uint64, position int) bool {
		if string(binary.BigEndian.AppendUint64(nil, last)) != "ADIANCE\n" || position <= before && buffered < before {
			return false
		}
		next = position - before
		return true
	})
	return next
}

// xbm finds the end of an XBM picture, which is a part of a C program. The source is xbm_parser.c.
type xbm struct {
	last  uint16 // The last 2 bytes.
	count int    // The number of definitions in the present picture.
}

// findEnd implements [finder].
func (x *xbm) findEnd(in *input) int {
	const definition = '\n'<<56 | '#'<<48 | 'd'<<40 | 'e'<<32 | 'f'<<24 | 'i'<<16 | 'n'<<8 | 'e'
	next := avcodec.NotFound
	in.find(func(last uint64, position int) bool {
		x.last = x.last<<8 | uint16(byte(last))
		if last == definition {
			if x.count++; x.count == 1 {
				next = position - 7
				return true
			}
		}
		if x.last == ';'<<8|'\n' {
			next, x.count = position, 0
			return true
		}
		return false
	})
	return next
}

// cri finds the first part of the next Cintel picture. The source is cri_parser.c.
type cri struct {
	count int    // The number of parts.
	kind  uint32 // The type of the last part.
	read  int    // The number of bytes after the last part.
	skip  int32  // The number of bytes that are left in the part.
}

// findEnd implements [finder].
func (c *cri) findEnd(in *input) int {
	const start = 0x0100000004000000 // The type and the size of the first part.
	next := avcodec.NotFound
	in.find(func(last uint64, position int) bool {
		c.read++
		if c.skip > 0 {
			if c.skip--; c.skip == 0 {
				c.read = 0
			}
		} else if last != start {
			return false
		}
		if c.skip == 0 && c.read >= 8 {
			c.skip, c.kind = int32(bits.ReverseBytes32(uint32(last))), uint32(last>>32)
			c.read = 0
			c.count++
		}
		if c.kind == start>>32 && c.skip == 4 && c.read == 0 && c.count > 1 {
			next = position - 8
			return true
		}
		return false
	})
	return next
}

// xwd reads the size of the picture from its header. The source is xwd_parser.c.
type xwd struct {
	left   int32 // The number of bytes that are left, and one more.
	header []byte
}

// findEnd implements [finder].
func (x *xwd) findEnd(in *input) int {
	const headerSize, version, colorSize = 100, 7, 12
	for i, b := range in.data {
		if x.left > 0 {
			if x.left--; x.left == 0 {
				return i
			}
			continue
		}
		if len(x.header) == headerSize {
			copy(x.header, x.header[1:])
			x.header = x.header[:headerSize-1]
		}
		x.header = append(x.header, b)
		if field := binary.BigEndian.Uint32; len(x.header) == headerSize && field(x.header[4:]) == version {
			size, height, lineSize, colors := field(x.header), field(x.header[20:]), field(x.header[48:]), field(x.header[76:])
			in.Started = true
			x.left = int32(size + colors*colorSize + height*lineSize - headerSize + 1)
			x.header = x.header[:0]
		}
	}
	return avcodec.NotFound
}

// rw2 finds the start of the next raw picture of a Panasonic camera. The source is rw2_parser.c.
type rw2 struct{}

// rw2Start is the start of a picture.
const rw2Start = "IIU\x00"

// findEnd implements [finder].
func (rw2) findEnd(in *input) int {
	readRW2(in)
	if in.parser.Complete {
		return len(in.data)
	}
	next, start := avcodec.NotFound, binary.BigEndian.Uint32([]byte(rw2Start))
	for i, b := range in.data {
		if in.State = in.State<<8 | uint32(b); in.State == start {
			if in.Started = !in.Started; !in.Started {
				next = i - 3
				break
			}
		}
	}
	return next
}

// readRW2 reads the size of the picture from the header, if the data starts with it.
//
// Parameters:
//   - in: the data.
func readRW2(in *input) {
	little, data := binary.LittleEndian, in.data
	if len(data) < 8 || string(data[:4]) != rw2Start {
		return
	}
	directory := int64(little.Uint32(data[4:]))
	if directory < 8 || directory+2 > int64(len(data)) {
		return
	}
	entries := data[directory+2:]
	var width, height, colors, depth int32
	for range min(int(little.Uint16(data[directory:])), len(entries)/12) {
		value := little.Uint32(entries[8:])
		if little.Uint16(entries[2:]) == 3 {
			value &= 0xFFFF
		}
		switch little.Uint16(entries) {
		case 2:
			width = int32(value)
		case 3:
			height = int32(value)
		case 9:
			colors = int32(value)
		case 10:
			depth = int32(value)
		}
		entries = entries[12:]
	}
	if width <= 0 || height <= 0 || colors < 1 || colors > 4 {
		return
	}
	in.parser.Width, in.parser.Height = int(width), int(height)
	in.parser.Format = [4]avutil.PixelFormat{
		avutil.PixelFormatBAYERRGGB16LE, avutil.PixelFormatBAYERGRBG16LE, avutil.PixelFormatBAYERGBRG16LE, avutil.PixelFormatBAYERBGGR16LE,
	}[colors-1]
	in.stream.Color.Transfer = avutil.TransferLinear
	if depth >= 8 && depth <= 16 {
		in.stream.BitsPerRawSample = int(depth)
	}
}
