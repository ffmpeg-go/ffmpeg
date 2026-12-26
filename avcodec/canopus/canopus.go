// Canopus common routines
// Copyright (c) 2015 Vittorio Giovara <vittorio.giovara@gmail.com>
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

// Ported to Go from libavcodec/canopus.c and libavcodec/hq_common.c in FFmpeg 9.1.

// Package canopus decodes the codecs of the editing programs and the capture cards of Canopus and Grass Valley: HQ, HQA, HQX and
// the lossless codec.
package canopus

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// gray is the middle of the range of a sample with 8 bits.
const gray = 0x80

// macroblockSize is the number of rows and columns in a macroblock.
const macroblockSize = 16

func init() {
	picture.Register(avcodec.Descriptor{Name: "cllc", LongName: "Canopus Lossless Codec"}, openLossless)
	picture.Register(avcodec.Descriptor{Name: "hq_hqa", LongName: "Canopus HQ/HQA"}, openHQ)
	picture.Register(avcodec.Descriptor{Name: "hqx", LongName: "Canopus HQX", Options: []string{"threads"}}, openHQX)
}

// reader has the parts that are the same in all decoders of this package.
type reader struct {
	picture.Base
}

// readInfo reads the information that can be at the start of a packet. It returns the data of the picture.
//
// Parameters:
//   - packet: the data of the packet.
func (d *reader) readInfo(packet []byte) ([]byte, error) {
	const (
		headerSize = 8
		// shortSize is the size of the information if it has only the shape of the pixels.
		shortSize = 0x18
	)
	if len(packet) < headerSize {
		return nil, picture.Invalid("size of the packet")
	}
	if string(packet[:4]) != "INFO" {
		return packet, nil
	}
	b := bitio.NewBytes(packet[4:])
	size := int(b.Little32())
	if size > b.Left() {
		return nil, picture.Invalid("size of the information")
	}
	info := bitio.NewBytes(b.Next(size))
	info.Skip(8)
	if x, y := int32(info.Little32()), int32(info.Little32()); x != 0 && y != 0 {
		d.Stream.SampleAspect, _ = avutil.Reduce(int64(x), int64(y), 255)
	}
	if size != shortSize {
		info.Skip(16 + 8) // An unknown part, and the name of the part with the order of the fields.
		switch info.Little32() {
		case 0:
			d.Stream.FieldOrder = avcodec.FieldTopTop
		case 1:
			d.Stream.FieldOrder = avcodec.FieldBottomBottom
		case 2:
			d.Stream.FieldOrder = avcodec.FieldProgressive
		}
	}
	return b.Rest(), nil
}

// place is the position of a block in a macroblock.
type place struct {
	plane int // The plane of the frame.
	shift int // The plane has 1<<shift times fewer columns than the picture.
	x     int // The first column of the block in the macroblock.
	row   int // The row of blocks, 0 or 1.
	index int // The number of the block in its plane.
}

// newPlaces returns the positions of all blocks of a macroblock, in the sequence of the stream.
//
// Parameters:
//   - shift: 1 if the chroma planes have half of the columns, or 0.
//   - planes: the planes in the sequence of the stream.
func newPlaces(shift int, planes ...int) (places []place) {
	for _, plane := range planes {
		p := place{plane: plane}
		if plane == 1 || plane == 2 {
			p.shift = shift
		}
		columns := 2 >> p.shift
		for p.index = range 2 * columns {
			p.x, p.row = p.index%columns*8, p.index/columns
			places = append(places, p)
		}
	}
	return places
}

// isChroma tells if the block is in a plane with chroma.
func (p *place) isChroma() bool { return p.plane == 1 || p.plane == 2 }

// find returns the index of the first sample of the block in its plane, and the distance between its rows.
//
// Parameters:
//   - x, y: the position of the macroblock in the picture.
//   - stride: the number of samples from one row of the plane to the next row.
//   - isInterlaced: true if the two rows of blocks have the lines of different fields.
func (p *place) find(x, y, stride int, isInterlaced bool) (offset, step int) {
	x = x>>p.shift + p.x
	if isInterlaced {
		return (y+p.row)*stride + x, 2 * stride
	}
	return (y+8*p.row)*stride + x, stride
}

// patternCodes has the lengths and the values of the codes that tell which of four blocks have data.
var patternCodes = bitio.MustVLC(5, bitio.CodesFromLengths(
	[]int8{2, 4, 4, 4, 4, 4, 4, 4, 4, 4, 5, 5, 5, 5, 5, 5},
	[]uint8{0xf, 0x0, 0xe, 0xd, 0xb, 0x7, 0x3, 0xc, 0x5, 0xa, 0x9, 0x6, 0x1, 0x2, 0x4, 0x8},
))

// readPattern reads a bit for each block of a macroblock with alpha. The bit is set if the block has data.
//
// Parameters:
//   - r: the bitstream.
//   - places: the positions of the blocks.
func readPattern(r *bitio.Reader, places []place) (pattern int) {
	bits := int(r.VLC(patternCodes))
	for i := range places {
		p := &places[i]
		mask := 1 << p.index
		if p.shift != 0 {
			mask = 3 << (2 * p.index) // One block of chroma is for two blocks of luma.
		}
		if bits&mask != 0 {
			pattern |= 1 << i
		}
	}
	return pattern
}
