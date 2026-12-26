// drawing of lines
// Copyright (c) 2012-2013 Paul B Mahol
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

// Ported to Go from libavfilter/avf_avectorscope.c and libavfilter/vf_ciescope.c in FFmpeg 9.1.

package draw

// smoothUnit is the distance between two pixels for [SmoothLine].
const smoothUnit = 0xff0000

// Line calls a function for each pixel of a line. It uses the method of Bresenham.
//
// Parameters:
//   - x0, y0, x1, y1: the ends of the line.
//   - dot: draws a pixel.
func Line(x0, y0, x1, y1 int, dot func(x, y int)) {
	dx, sx := direction(x0, x1)
	dy, sy := direction(y0, y1)
	rest := -dy / 2
	if dx > dy {
		rest = dx / 2
	}
	for {
		dot(x0, y0)
		if x0 == x1 && y0 == y1 {
			return
		}
		last := rest
		if last > -dx {
			rest -= dy
			x0 += sx
		}
		if last < dy {
			rest += dx
			y0 += sy
		}
	}
}

// SmoothLine calls a function for each pixel near a line.
//
// Parameters:
//   - x0, y0, x1, y1: the ends of the line.
//   - dot: draws a pixel. Its last parameter is the distance to the line, from 0 to 0xffffff.
func SmoothLine(x0, y0, x1, y1 int, dot func(x, y, distance int)) {
	dx, sx := direction(x0, x1)
	dy, sy := direction(y0, y1)
	unit := 1
	if dx+dy != 0 {
		unit = 0xffffff / (dx + dy)
	}
	dx *= unit
	dy *= unit
	rest := dx - dy
	for {
		distance := rest - dx + dy
		dot(x0, y0, max(distance, -distance))
		last, x := rest, x0
		if 2*last >= -dx {
			if x0 == x1 {
				return
			}
			if last+dy < smoothUnit {
				dot(x0, y0+sy, last+dy)
			}
			rest -= dy
			x0 += sx
		}
		if 2*last <= dy {
			if y0 == y1 {
				return
			}
			if dx-last < smoothUnit {
				dot(x+sx, y0, dx-last)
			}
			rest += dx
			y0 += sy
		}
	}
}

// direction returns the distance between two coordinates and the step from the first to the second.
//
// Parameters:
//   - from, to: the coordinates.
func direction(from, to int) (distance, step int) {
	if from < to {
		return to - from, 1
	}
	return from - to, -1
}
