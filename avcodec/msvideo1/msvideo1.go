// Microsoft Video-1 Decoder
// Copyright (C) 2003 The FFmpeg project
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

// Ported to Go from libavcodec/msvideo1.c in FFmpeg 9.1.

// Package msvideo1 decodes Microsoft Video 1.
package msvideo1

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	picture.Register(avcodec.Descriptor{Name: "msvideo1", LongName: "Microsoft Video 1"},
		func(stream *avcodec.Parameters, _ *avutil.Options) (picture.Reader, error) {
			d := &decoder{Kept: picture.NewKept(stream)}
			if stream.Width < picture.BlockSize || stream.Height < picture.BlockSize {
				return nil, picture.Invalid("size of the picture")
			}
			d.Stream.PixelFormat = avutil.PixelFormatRGB555LE
			if stream.BitsPerCodedSample == 8 {
				d.Stream.PixelFormat = avutil.PixelFormatPAL8
				if len(stream.Extradata) >= 4*len(d.palette) {
					copy(avutil.Bytes(d.palette[:]), stream.Extradata)
				}
			}
			return d, nil
		})
}

// decoder decodes a stream. Each block of a picture has 1, 2 or 8 colors.
type decoder struct {
	picture.Kept
	palette [256]uint32
}

// ReadPicture implements [picture.Reader].
func (d *decoder) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	const most = 512 // The largest number of blocks for one byte.
	if len(packet.Data) < (d.Stream.Width/picture.BlockSize)*(d.Stream.Height/picture.BlockSize)/most {
		return nil, picture.Invalid("size of the packet")
	}
	f, err := d.Previous()
	if err != nil {
		return nil, err
	}
	r := bitio.NewBytes(packet.Data)
	if f.PixelFormat == avutil.PixelFormatPAL8 {
		picture.UpdatePalette(&d.palette, packet)
		if read(f, f.Data[0], f.Linesize[0], &r, readIndexes) {
			copy(picture.Palette(f), d.palette[:])
		}
	} else {
		read(f, avutil.View[uint16](f.Data[0]), f.Linesize[0]/2, &r, readColors)
	}
	return d.Show()
}

// read changes a picture. The lowest row of blocks is the first in the packet. The result is false if the packet ends before
// the last block.
//
// Parameters:
//   - f: the previous picture.
//   - pixels: the pixels of the picture.
//   - stride: the number of pixels in a row of the memory.
//   - r: the data.
//   - paint: makes the block for an instruction. The result is false if the packet does not have the colors.
func read[T picture.Value](f *avutil.Frame, pixels []T, stride int, r *bitio.Bytes,
	paint func(block *picture.Block[T], code uint16, r *bitio.Bytes) bool) bool {
	const (
		skip     = 0x8400 // The low 10 bits are the number of blocks.
		skipMask = 0xFC00
	)
	var block picture.Block[T]
	left := 0 // The number of blocks that do not change.
	for y := f.Height/picture.BlockSize - 1; y >= 0; y-- {
		row := pixels[y*picture.BlockSize*stride:]
		for x := 0; x < f.Width/picture.BlockSize; x++ {
			if left > 0 {
				n := min(left, f.Width/picture.BlockSize-x)
				left, x = left-n, x+n-1
				continue
			}
			if r.Left() < 2 {
				return false
			}
			code := r.Little16()
			if code&skipMask == skip {
				// If the number is zero, FFmpeg skips all blocks to the end, because the number becomes negative.
				if left = int(code&^skipMask) - 1; left < 0 {
					left = f.Width * f.Height
				}
				continue
			}
			if !paint(&block, code, r) {
				return false
			}
			block.Put(row[x*picture.BlockSize:], stride)
		}
	}
	return true
}

// position returns the position in a block for a flag. The first flag is for the first pixel of the lowest row.
//
// Parameters:
//   - i: the number of the flag.
func position(i int) int { return i ^ 12 }

// readIndexes makes a block from the indexes of colors.
//
// Parameters:
//   - block: the block.
//   - code: the instruction. If the block has more than one color, it has a flag for each pixel.
//   - r: the indexes.
func readIndexes(block *picture.Block[byte], code uint16, r *bitio.Bytes) bool {
	switch {
	case code < 0x8000:
		return paintTwo(block, code, r.Next(2))
	case code >= 0x9000:
		return paintEight(block, code, r.Next(8))
	}
	block.Fill(byte(code))
	return true
}

// readColors makes a block from colors with 15 bits. The parameters are the same as for [readIndexes].
func readColors(block *picture.Block[uint16], code uint16, r *bitio.Bytes) bool {
	const hasEight = 0x8000 // This flag is in the first color.
	if code >= 0x8000 {
		block.Fill(code)
		return true
	}
	if r.Left() < 4 {
		return false
	}
	var colors [8]uint16
	colors[0], colors[1] = r.Little16(), r.Little16()
	if colors[0]&hasEight == 0 {
		return paintTwo(block, code, colors[:2])
	}
	if r.Left() < 12 {
		return false
	}
	for i := range colors[2:] {
		colors[2+i] = r.Little16()
	}
	return paintEight(block, code, colors[:])
}

// paintTwo makes a block with two colors.
//
// Parameters:
//   - block: the block.
//   - flags: a flag for each pixel. If it is zero, the pixel has the second color.
//   - colors: the colors. If they are not there, the result is false.
func paintTwo[T picture.Value](block *picture.Block[T], flags uint16, colors []T) bool {
	if len(colors) < 2 {
		return false
	}
	both := [2]T{colors[1], colors[0]}
	for i := range block {
		block[position(i)] = both[flags&1]
		flags >>= 1
	}
	return true
}

// paintEight makes a block with two colors in each quarter. The parameters are the same as for [paintTwo].
func paintEight[T picture.Value](block *picture.Block[T], flags uint16, colors []T) bool {
	if len(colors) < 8 {
		return false
	}
	all := [8]T(colors)
	for i := range block {
		quarter := i>>1&4 | i&2
		block[position(i)] = all[quarter+int(flags&1^1)]
		flags >>= 1
	}
	return true
}
