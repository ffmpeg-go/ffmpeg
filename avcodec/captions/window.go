// Windows of digital captions (CEA-708)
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

// These are the limits of a screen.
const (
	windowCount    = 8
	maximumRows    = 15
	maximumColumns = 42
)

// direction is the direction in which a window writes or moves its text.
type direction uint8

// These are the values of [direction].
const (
	leftToRight direction = iota
	rightToLeft
	topToBottom
	bottomToTop
)

// opacity tells how much of the image is visible through a color.
type opacity uint8

// These are the values of [opacity].
const (
	solid opacity = iota
	flashing
	translucent
	transparent
)

// penSize is the size of the characters.
type penSize uint8

// These are the values of [penSize].
const (
	small penSize = iota
	standard
	large
)

// ink is a color with its opacity. The color has 2 bits for each of red, green and blue.
type ink struct {
	color   uint8
	opacity opacity
}

// pen contains the properties of the characters.
type pen struct {
	size                   penSize
	font                   uint8
	italic, underline      bool
	foreground, background ink
}

// defaultPen is the pen of a new window.
var defaultPen = pen{size: standard, foreground: ink{color: 0x2A}}

// penStyles contains the pens to which a command can refer by number.
var penStyles = func() (styles [7]pen) {
	for i, font := range []uint8{0, 1, 2, 3, 4, 3, 4} {
		styles[i] = defaultPen
		styles[i].font = font
		if i >= 5 {
			styles[i].background.opacity = transparent
		}
	}
	return styles
}()

// windowStyle contains the properties of a window that have an effect on the text.
type windowStyle struct {
	print, scroll direction
}

// windowStyles contains the styles to which a command can refer by number.
var windowStyles = [7]windowStyle{
	{leftToRight, bottomToTop}, {leftToRight, bottomToTop}, {leftToRight, bottomToTop}, {leftToRight, bottomToTop},
	{leftToRight, bottomToTop}, {leftToRight, bottomToTop}, {topToBottom, rightToLeft},
}

// cell is one character of a window. The character is zero if the cell is empty.
type cell struct {
	character rune
	pen       pen
}

// window is a rectangle with text. The text has its own position in the window.
type window struct {
	defined, visible bool
	relative         bool  // The position is a percentage of the screen.
	anchor           uint8 // The point of the window to which the position refers, from 0 (top left) to 8 (bottom right).
	x, y             uint8
	rows, columns    int // The size. It is at least 1 if the window is defined.
	style            windowStyle
	pen              pen

	row, column int // The position of the next character.
	cells       [maximumRows][maximumColumns]cell
}

// newWindow returns a window that is not defined yet.
func newWindow() window { return window{style: windowStyles[0], pen: defaultPen} }

// clear removes the text.
func (w *window) clear() { w.cells = [maximumRows][maximumColumns]cell{} }

// lines returns the first row with text and the row after the last one. The two numbers are equal if the window is empty.
func (w *window) lines() (first, end int) {
	first = maximumRows
	for row := range w.cells {
		if from, to := span(&w.cells[row]); from < to {
			first, end = min(first, row), row+1
		}
	}
	return min(first, end), end
}

// span returns the first column with text and the column after the last one. The two numbers are equal if the row is empty.
//
// Parameters:
//   - row: the row.
func span(row *[maximumColumns]cell) (first, end int) {
	for first < maximumColumns && row[first].character == 0 {
		first++
	}
	for end = maximumColumns; end > first && row[end-1].character == 0; {
		end--
	}
	return first, end
}

// write puts a character at the current position.
//
// Parameters:
//   - c: the character.
func (w *window) write(c rune) {
	w.cells[w.row][w.column] = cell{c, w.pen}
	if !w.move(w.style.print) {
		w.newLine()
	}
}

// move moves the position by one character. The result is false if the position is at the edge of the window.
//
// Parameters:
//   - d: the direction.
func (w *window) move(d direction) bool {
	switch {
	case d == leftToRight && w.column+1 < maximumColumns:
		w.column++
	case d == rightToLeft && w.column > 0:
		w.column--
	case d == topToBottom && w.row+1 < maximumRows:
		w.row++
	case d == bottomToTop && w.row > 0:
		w.row--
	default:
		return false
	}
	return true
}

// backward moves the position to the previous character.
func (w *window) backward() { w.move(w.style.print ^ 1) }

// newLine moves the position to the start of the next line. It moves the text if there is no more space.
func (w *window) newLine() {
	switch d := w.style.scroll; d {
	case leftToRight, rightToLeft:
		next := w.column + 1
		if d == leftToRight {
			next = w.column - 1
		}
		if next < 0 || next >= w.columns {
			w.scroll(d)
		} else {
			w.column = next
		}
		w.row = 0
		if w.style.print != topToBottom {
			w.row = w.rows - 1
		}
	default:
		next := w.row + 1
		if d == topToBottom {
			next = w.row - 1
		}
		if next < 0 || next >= w.rows {
			w.scroll(d)
		} else {
			w.row = next
		}
		w.column = 0
		if w.style.print != leftToRight {
			w.column = w.columns - 1
		}
	}
}

// scroll moves the text by one line. It removes the line that goes out of the window.
//
// Parameters:
//   - d: the direction.
func (w *window) scroll(d direction) {
	switch d {
	case topToBottom:
		copy(w.cells[1:], w.cells[:])
		w.cells[0] = [maximumColumns]cell{}
	case bottomToTop:
		copy(w.cells[:], w.cells[1:])
		w.cells[maximumRows-1] = [maximumColumns]cell{}
	default:
		for i := range w.cells {
			row := &w.cells[i]
			if d == leftToRight {
				copy(row[1:], row[:])
				row[0] = cell{}
			} else {
				copy(row[:], row[1:])
				row[maximumColumns-1] = cell{}
			}
		}
	}
}
