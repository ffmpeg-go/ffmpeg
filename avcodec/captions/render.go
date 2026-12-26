// Text of digital captions (CEA-708)
// Copyright (c) 2017 Videolabs, VideoLAN and VLC authors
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

// Ported to Go from modules/codec/cea708.c in VLC 4.0 (development version).

package captions

import (
	"fmt"
	"strings"

	"github.com/ffmpeg-go/ffmpeg/avcodec/ass"
)

// These are the sizes of the grid to which the positions of the windows refer.
const (
	gridRows        = 75
	gridColumns     = 210 // For images of 16:9.
	gridColumns43   = 160 // For images of 4:3.
	percent         = 100
	marginFraction  = 10 // The grid does not use this part of the width and the height at each side: one tenth.
	lineBreak       = `\N`
	anchorsInARow   = 3
	bottomRightEdge = 8 // The largest number of an anchor.
)

// render returns the text of each visible window, with ASS markup.
func (s *service) render() (screen []string) {
	for i := range s.windows {
		if w := &s.windows[i]; w.visible {
			if text := w.text(); text != "" {
				screen = append(screen, w.position(s.gridColumns)+text)
			}
		}
	}
	return screen
}

// position returns the markup for the position of the text.
//
// Parameters:
//   - columns: the number of columns on the grid of the screen.
func (w *window) position(columns int) string {
	first, end := w.lines()
	anchor := int(min(w.anchor, bottomRightEdge))
	horizontal, vertical := anchor%anchorsInARow, anchor/anchorsInARow

	// inside converts a position on the grid to a position on the screen.
	inside := func(value, grid, size int) float64 {
		margin := float64(size) / marginFraction
		return margin + float64(float64(value)/float64(grid)*(float64(size)-float64(2*margin)))
	}
	rows := gridRows
	if w.relative {
		columns, rows = percent, percent
	}
	x, y := inside(int(w.x), columns, ass.DefaultWidth), inside(int(w.y), rows, ass.DefaultHeight)
	// The position refers to the full window, but the markup refers to the rows with text.
	rowHeight := float64(ass.DefaultHeight) * (marginFraction - 1) / marginFraction / maximumRows
	below := max(w.rows-end, 0)
	y += float64(rowHeight * [...]float64{float64(first), float64(first-below) / 2, float64(-below)}[vertical])
	// The numbers of the alignment are in the order of the keys on a keyboard: 7 is at the top, on the left.
	return fmt.Sprintf(`{\an%d\pos(%.0f,%.0f)}`, 7-anchorsInARow*vertical+horizontal, x, y)
}

// text returns the text of a window, or empty if all characters are spaces.
func (w *window) text() string {
	var b strings.Builder
	last := defaultPen
	first, end := w.lines()
	for row := first; row < end; row++ {
		cells := w.cells[row][:]
		from, to := span(&w.cells[row])
		for to > from && isBlank(cells[to-1]) {
			to--
		}
		if from == to {
			continue
		}
		if b.Len() > 0 {
			b.WriteString(lineBreak)
		}
		for start := from; start < to; {
			stop := start + 1
			for stop < to && cells[stop].pen == cells[start].pen {
				stop++
			}
			b.WriteString(cells[start].pen.markup(last))
			last = cells[start].pen
			writeCells(&b, cells[start:stop])
			start = stop
		}
	}
	return b.String()
}

// isBlank tells if a character is not visible.
//
// Parameters:
//   - c: the character.
func isBlank(c cell) bool { return c.character == 0 || c.character == ' ' || c.character == '\u00A0' }

// writeCells adds the characters of a part of a row to a text.
//
// Parameters:
//   - b: the text.
//   - cells: the characters.
func writeCells(b *strings.Builder, cells []cell) {
	var plain strings.Builder
	for _, c := range cells {
		plain.WriteRune(max(c.character, ' '))
	}
	b.WriteString(ass.Escape(plain.String(), "", false))
}

// markup returns the ASS codes that change one pen to another pen, or empty if they are equal.
//
// Parameters:
//   - before: the pen of the text before this text.
func (p pen) markup(before pen) string {
	var b strings.Builder
	// change adds a code if a property is different.
	change := func(isDifferent bool, format string, values ...any) {
		if isDifferent {
			fmt.Fprintf(&b, format, values...)
		}
	}
	change(p.italic != before.italic, `\i%d`, digit(p.italic))
	change(p.underline != before.underline, `\u%d`, digit(p.underline))
	change(p.fontName() != before.fontName(), `\fn%s`, p.fontName())
	change(p.fontSize() != before.fontSize(), `\fs%d`, p.fontSize())
	change(p.foreground.color != before.foreground.color, `\1c&H%06X&`, color(p.foreground.color))
	change(p.foreground.alpha() != before.foreground.alpha(), `\1a&H%02X&`, p.foreground.alpha())
	change(p.background.color != before.background.color, `\3c&H%06X&`, color(p.background.color))
	change(p.background.alpha() != before.background.alpha(), `\3a&H%02X&`, p.background.alpha())
	if b.Len() == 0 {
		return ""
	}
	return "{" + b.String() + "}"
}

// digit returns the value of a code that is on or off.
//
// Parameters:
//   - on: true for 1.
func digit(on bool) int {
	if on {
		return 1
	}
	return 0
}

// fontName returns the name of a font that is similar to the font of the pen.
func (p pen) fontName() string {
	switch p.font {
	case 0, 1, 3: // These fonts have characters with equal widths.
		return fontName
	}
	return ass.DefaultFont
}

// fontSize returns the size of the characters.
func (p pen) fontSize() int {
	switch p.size {
	case small:
		return fontSize * 7 / 10
	case large:
		return fontSize * 13 / 10
	}
	return fontSize
}

// alpha returns how much of the image is visible through the color, from 0 (nothing) to 255.
func (i ink) alpha() int {
	switch i.opacity {
	case translucent:
		return 128
	case transparent:
		return 255
	}
	return 0
}

// color converts a color to the format of ASS, which has red in the lowest bits.
//
// Parameters:
//   - c: the color. It has 2 bits for each of red, green and blue.
func color(c uint8) uint32 {
	levels := [4]uint32{0, 0x3F, 0xF0, 0xFF}
	return levels[c&3]<<16 | levels[c>>2&3]<<8 | levels[c>>4&3]
}
