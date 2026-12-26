// SoX Effect Spectrogram
// Copyright (c) 2008-9 robs@users.sourceforge.net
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

// Ported to Go from src/spectrogram.c in sox_ng 14.9.0.1.

package spectrogram

import (
	_ "embed"
	"image"
	"image/color"
)

const (
	fontWidth   = 5
	fontHeight  = 12
	letterWidth = fontWidth + 1 // With the space between two letters.
)

// font has the characters from the space to "~", and a character for all others. Each byte is one line, and the first bit is
// the pixel at the left.
//
//go:embed font.bin
var font []byte

// canvas is a picture with the position (0, 0) at the bottom left. It ignores the pixels outside.
type canvas struct {
	*image.Paletted
	width, height int
}

// newCanvas returns a picture in the color of the background.
//
// Parameters:
//   - width, height: the size.
//   - palette: the colors.
func newCanvas(width, height int, palette color.Palette) canvas {
	return canvas{image.NewPaletted(image.Rect(0, 0, width, height), palette), width, height}
}

// set changes one pixel.
//
// Parameters:
//   - x, y: the position.
//   - c: the position of the color in the palette.
func (p canvas) set(x, y int, c uint8) {
	if x >= 0 && x < p.width && y >= 0 && y < p.height {
		p.Pix[(p.height-1-y)*p.Stride+x] = c
	}
}

// horizontal draws a line.
//
// Parameters:
//   - x, y: the position of the first pixel at the left.
//   - length: the number of pixels.
func (p canvas) horizontal(x, y, length int) {
	for i := range length {
		p.set(x+i, y, grid)
	}
}

// vertical draws a line.
//
// Parameters:
//   - x, y: the position of the first pixel at the bottom.
//   - length: the number of pixels.
func (p canvas) vertical(x, y, length int) {
	for i := range length {
		p.set(x, y+i, grid)
	}
}

// print writes a text from left to right.
//
// Parameters:
//   - x, y: the position of the top left corner.
//   - c: the color.
//   - s: the text.
func (p canvas) print(x, y int, c uint8, s string) {
	letters(s, func(across, down int) { p.set(x+across, y-down, c) })
}

// printUp writes a text from the bottom to the top.
//
// Parameters: refer to print.
func (p canvas) printUp(x, y int, c uint8, s string) {
	letters(s, func(across, down int) { p.set(x+down, y+across, c) })
}

// letters calls a function for each pixel of a text.
//
// Parameters:
//   - s: the text.
//   - draw: gets the distance from the top left corner.
func letters(s string, draw func(across, down int)) {
	for i := range len(s) {
		at := '~' + 1 - ' '
		if s[i] >= ' ' && s[i] <= '~' {
			at = rune(s[i] - ' ')
		}
		for down, line := range font[int(at)*fontHeight:][:fontHeight] {
			for across := range fontWidth {
				if line<<across&0x80 != 0 {
					draw(i*letterWidth+across, down)
				}
			}
		}
	}
}

// textWidth returns the width of a text in pixels.
//
// Parameters:
//   - s: the text.
func textWidth(s string) int { return len(s) * letterWidth }
