// values near a value
// Copyright (c) 2012-2013 Oka Motofumi (chikuzen.mo at gmail dot com)
// Copyright (c) 2015 Paul B Mahol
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

// Ported to Go from libavfilter/convolution.h in FFmpeg 9.1.

package picture

import "github.com/avsuite-go/ffmpeg/internal/pixels"
import "github.com/avsuite-go/ffmpeg/avutil"

// neighborhood describes the values near a value that a filter needs.
type neighborhood struct {
	across, down int  // The number of values on each side, and the number of rows above and below.
	repeat       bool // Repeat the first and the last row. If it is false, the rows are a reflection of the picture.
	columns      bool // Repeat the first and the last column. If it is false, the columns are a reflection of the picture.
}

// reflect returns the position of the value that replaces a value outside the picture. The picture has a mirror at the center
// of its first and last value.
//
// Parameters:
//   - position: the position.
//   - last: the last position in the picture.
func reflect(position, last int) int {
	if last == 0 {
		return 0
	}
	for position < 0 || position > last {
		if position < 0 {
			position = -position
		} else {
			position = 2*last - position
		}
	}
	return position
}

// each calculates the rows of a plane from the values near each value. All values have the type uint16.
//
// Parameters:
//   - out: receives the values.
//   - in: the picture. It must not use the same memory as out.
//   - plane: the index of the plane.
//   - calculate: calculates one row. The parameter rows has the rows of the picture from the top to the bottom. Each one
//     has more values at its two ends, thus rows[i][x+across] is the value above or below dst[x].
func (n neighborhood) each(out, in *avutil.Frame, plane int, calculate func(dst []uint16, rows [][]uint16)) {
	width, height := pixels.PlaneSize(in, plane)
	wide := in.PixelFormat.Descriptor().Component[0].Depth > 8
	count, length := 2*n.down+1, width+2*n.across
	buffer := make([]uint16, (count+1)*length)
	result := buffer[count*length:][:width]

	// The buffer keeps the rows near the current row. The row y has the position y%count.
	next := 0 // The first row that is not in the buffer.
	load := func(y int) {
		row := buffer[y%count*length:][:length]
		center := row[n.across:][:width]
		if wide {
			copy(center, pixels.PlaneRow[uint16](in, plane, y, width))
		} else {
			widen.Best(center, pixels.PlaneRow[uint8](in, plane, y, width))
		}
		for i := 1; i <= n.across; i++ {
			before, after := 0, width-1
			if !n.columns {
				before, after = reflect(-i, width-1), reflect(width-1+i, width-1)
			}
			row[n.across-i], row[n.across+width-1+i] = center[before], center[after]
		}
	}
	rows := make([][]uint16, count)
	for y := range height {
		for ; next <= min(y+n.down, height-1); next++ {
			load(next)
		}
		for i := range rows {
			at := y + i - n.down
			if n.repeat {
				at = min(max(at, 0), height-1)
			} else {
				at = reflect(at, height-1)
			}
			rows[i] = buffer[at%count*length:][:length]
		}
		if wide {
			calculate(pixels.PlaneRow[uint16](out, plane, y, width), rows)
		} else {
			calculate(result, rows)
			narrow.Best(pixels.PlaneRow[uint8](out, plane, y, width), result)
		}
	}
}
