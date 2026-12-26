// Parser for GIF pictures
// Copyright (c) 2018 Paul B Mahol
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

// Ported to Go from libavcodec/gif_parser.c in FFmpeg 9.1.

package pictureparse

import (
	"bytes"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// gifState is the part of a GIF file that the parser examines.
type gifState int

const (
	gifBlock          gifState = iota // The start of a block.
	gifHeader                         // The header of the file and the colors.
	gifExtension                      // The start of an extension.
	gifExtensionBlock                 // The contents of an extension.
	gifImage                          // The header of a picture and its colors.
	gifImageBlock                     // The contents of a picture.
)

// gif finds the pictures of a GIF file. The extensions before a picture belong to it.
type gif struct {
	state                        gifState
	hasHeader, hasStart, isAtEnd bool // The parser found the header, the start of a picture and its end.
	index                        int  // The position in the present part.
	colorsSize                   int  // The size of the colors after a header.
	blockSize                    int
	kind                         byte // The type of the extension.
	delay                        int
	isKey                        bool
}

// changeState starts the next part.
//
// Parameters:
//   - state: the part.
func (g *gif) changeState(state gifState) { g.state, g.index, g.colorsSize = state, 0, 0 }

// readColorsSize reads the size of the colors.
//
// Parameters:
//   - flags: the byte with the size.
func (g *gif) readColorsSize(flags byte) {
	if g.colorsSize = 0; flags&0x80 != 0 {
		g.colorsSize = 3 << (flags&7 + 1)
	}
}

// findEnd implements [finder].
func (g *gif) findEnd(in *input) int {
	for i, b := range in.data {
		isComplete := g.hasStart && g.isAtEnd && g.hasHeader
		if g.state == gifBlock {
			switch rest := in.data[i:]; {
			case bytes.HasPrefix(rest, []byte("GIF87a")), bytes.HasPrefix(rest, []byte("GIF89a")):
				g.state, g.hasHeader, g.isKey = gifHeader, true, true
			case b == 0x21:
				g.state, g.hasStart, in.Started = gifExtension, true, true
				isComplete = g.isAtEnd && g.hasHeader
			case b == 0x2C:
				if isComplete {
					in.Started, g.isAtEnd = true, false
					g.changeState(gifImage)
					return i
				}
				g.state = gifImage
			case b == 0x3B:
				g.isAtEnd, g.hasHeader = true, false
			default:
				g.hasHeader = false
			}
		}

		switch g.state {
		case gifHeader:
			if g.index == 10 {
				g.readColorsSize(b)
			}
			if g.index >= 12+g.colorsSize {
				g.changeState(gifBlock)
				continue
			}
		case gifExtension:
			if isComplete {
				g.hasStart, in.Started, g.isAtEnd = false, false, false
				g.changeState(gifBlock)
				return i
			}
			if g.index == 1 {
				g.kind = b
			}
			if g.index >= 2 {
				g.blockSize, g.index, g.state = int(b), 0, gifExtensionBlock
				continue
			}
		case gifExtensionBlock:
			if g.kind == 0xF9 {
				switch g.index {
				case 0:
					g.delay = 0
				case 1:
					g.delay = int(b)
				case 2:
					g.delay |= int(b) << 8
				}
			}
			if g.index >= g.blockSize {
				if g.blockSize, g.index = int(b), 0; b == 0 {
					g.state = gifBlock
				}
				continue
			}
		case gifImage:
			if g.index == 9 {
				g.readColorsSize(b)
			}
			if g.index >= 10+g.colorsSize {
				g.changeState(gifImageBlock)
				continue
			}
		case gifImageBlock:
			if g.index == 0 {
				g.blockSize = int(b)
			}
			if g.index >= g.blockSize {
				if g.index = 0; g.blockSize == 0 {
					g.state, g.isAtEnd = gifBlock, true
				}
				continue
			}
		default:
			continue
		}
		g.index++
	}
	return avcodec.NotFound
}

// reset implements [resetter]. It describes the picture.
func (g *gif) reset(in *input, _ int) {
	info := in.parser
	info.Duration, info.Key, info.Picture = 10, avcodec.KeyNo, avutil.PictureP
	if g.delay != 0 {
		info.Duration = g.delay
	}
	if g.isKey {
		info.Key, info.Picture = avcodec.KeyYes, avutil.PictureI
	}
	g.isKey = false
}
