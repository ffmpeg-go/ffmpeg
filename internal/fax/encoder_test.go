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

package fax

import (
	"math/rand/v2"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// encoder compresses rows of random pixels. It uses all codes of the formats.
type encoder struct {
	bitio.Writer
	*rand.Rand
	width    int
	previous []byte // One byte for each pixel.
}

// run writes the length of a run.
//
// Parameters:
//   - color: 0 for white and 1 for black.
//   - length: the number of pixels.
func (e *encoder) run(color byte, length int) {
	for ; length >= 64; length -= min(length, 2560) / 64 * 64 {
		code := 63 + min(length, 2560)/64
		e.Bits(int(codeLengths[color][code]), uint32(codeBits[color][code]))
	}
	e.Bits(int(codeLengths[color][length]), uint32(codeBits[color][length]))
}

// next returns the column of the next change of the color, or the width.
//
// Parameters:
//   - row: the pixels.
//   - x: the first column to examine.
//   - color: the color before the change.
func next(row []byte, x int, color byte) int {
	for x < len(row) && row[x] == color {
		x++
	}
	return x
}

// pixels writes the rest of a row without compression.
//
// Parameters:
//   - row: the pixels.
func (e *encoder) pixels(row []byte) {
	white := 0
	for _, v := range row {
		if v == 0 {
			if white++; white == 5 {
				e.Bits(6, 1)
				white = 0
			}
			continue
		}
		e.Bits(white+1, 1)
		white = 0
	}
	e.Bits(7+white, 1)
	e.Bits(1, 0)
}

// writeRuns writes a row that does not depend on the previous row.
//
// Parameters:
//   - row: the pixels.
func (e *encoder) writeRuns(row []byte) {
	if e.IntN(20) == 0 {
		e.Bits(12, 15)
		e.pixels(row)
		return
	}
	color := byte(0)
	for x := 0; x < len(row) || x == 0; {
		end := next(row, x, color)
		e.run(color, end-x)
		if x = end; x == len(row) {
			return
		}
		color ^= 1
	}
}

// writeChanges writes a row that depends on the previous row.
//
// Parameters:
//   - row: the pixels.
func (e *encoder) writeChanges(row []byte) {
	color := byte(0)
	for x := 0; x < e.width; {
		// This is the first change in the previous row after the position to the opposite color.
		change := x
		if x > 0 || color == 1 {
			change = next(e.previous, x, color^1)
		}
		change = next(e.previous, change, color)
		following := next(e.previous, change, color^1)
		end := next(row, x, color)
		switch distance := end - change; {
		case following < end:
			e.Bits(4, 1)
			x = following
		case x == 0 && e.IntN(20) == 0:
			e.Bits(7, 1)
			e.Bits(3, 7)
			e.pixels(row)
			return
		case distance >= -3 && distance <= 3 && e.IntN(10) != 0:
			codes := [7][2]int{{7, 2}, {6, 2}, {3, 2}, {1, 1}, {3, 3}, {6, 3}, {7, 3}}
			c := codes[distance+3]
			e.Bits(c[0], uint32(c[1]))
			x = end
			color ^= 1
		default:
			e.Bits(3, 1)
			second := next(row, end, color^1)
			e.run(color, end-x)
			e.run(color^1, second-end)
			x = second
		}
	}
}

// encode compresses random pixels.
//
// Parameters:
//   - random: gives the pixels.
//   - width, height: the size of the picture.
//   - format: the type of the compression.
//   - hasMarkers: true to write a marker before each row.
//
// The result is the compressed data, and the pixels with one byte for each pixel.
func encode(random *rand.Rand, width, height int, format Format, hasMarkers bool) (data []byte, rows [][]byte) {
	e := &encoder{Writer: bitio.NewWriter(nil), Rand: random, width: width, previous: make([]byte, width)}
	for y := range height {
		row := make([]byte, width)
		copy(row, e.previous)
		if y == 0 || random.IntN(4) == 0 {
			color := byte(random.IntN(2))
			for x := 0; x < width; color ^= 1 {
				for end := x + 1 + random.IntN(1+random.IntN(width)); x < min(end, width); x++ {
					row[x] = color
				}
			}
		}
		for range random.IntN(4) {
			row[random.IntN(width)] ^= 1
		}
		if hasMarkers && format != Group4 && format != Modified {
			e.Bits(12, 1)
		}
		usesRuns := format != Group4
		if format == Group3Changes {
			usesRuns = y == 0 || random.IntN(4) == 0
			e.Flag(usesRuns)
		}
		if usesRuns {
			e.writeRuns(row)
		} else {
			e.writeChanges(row)
		}
		if format == Modified {
			e.Align()
		}
		rows = append(rows, row)
		e.previous = row
	}
	return e.Bytes(), rows
}
