// filter that makes a picture larger and keeps its edges sharp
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

// Ported to Go from libavfilter/vf_epx.c in FFmpeg 9.1.

package picture

import (
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "epx", Description: "Scale the input using EPX algorithm.", Options: []string{"n"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &enlarger{FormatFilter: pixels.NewFormatFilter(c, "rgba bgra argb abgr"), blockMaker: epx{}, factor: o.Int("n", 3, 2, 3)}, nil
		},
	})
}

// epx changes the color of a corner if the two pixels adjacent to it are equal.
type epx struct{}

// makeBlocks implements blockMaker.
func (epx) makeBlocks(dst [][]uint32, rows *nearRows) {
	above, row, below := rows.colors[nearReach-1], rows.colors[nearReach], rows.colors[nearReach+1]
	if len(dst) == 2 {
		enlarge2(dst[0], dst[1], above, row, below)
	} else {
		enlarge3(dst, above, row, below)
	}
}

// enlarge2 makes two rows of the output.
//
// Parameters:
//   - first, second: receive the rows.
//   - above, row, below: the row of the input and the adjacent rows. Refer to [nearRows].
func enlarge2(first, second, above, row, below []uint32) {
	for i := range len(row) - 2*nearReach {
		x := i + nearReach
		b, d, e, f, h := above[x], row[x-1], row[x], row[x+1], below[x]
		p, q := first[2*i:][:2], second[2*i:][:2]
		p[0], p[1], q[0], q[1] = e, e, e, e
		if b == h || d == f {
			continue
		}
		if d == b {
			p[0] = d
		}
		if b == f {
			p[1] = f
		}
		if d == h {
			q[0] = d
		}
		if h == f {
			q[1] = f
		}
	}
}

// enlarge3 makes three rows of the output.
//
// Parameters:
//   - dst: receives the rows.
//   - above, row, below: refer to [enlarge2].
func enlarge3(dst [][]uint32, above, row, below []uint32) {
	for index := range len(row) - 2*nearReach {
		x := index + nearReach
		e, p, q, r := row[x], dst[0][3*index:][:3], dst[1][3*index:][:3], dst[2][3*index:][:3]
		p[0], p[1], p[2], q[0], q[1], q[2], r[0], r[1], r[2] = e, e, e, e, e, e, e, e, e
		b, d, f, h := above[x], row[x-1], row[x+1], below[x]
		if b == h || d == f {
			continue
		}
		a, c, g, i := above[x-1], above[x+1], below[x-1], below[x+1]
		if d == b {
			p[0] = d
		}
		if d == b && e != c || b == f && e != a {
			p[1] = b
		}
		if b == f {
			p[2] = f
		}
		if d == b && e != g || d == h && e != a {
			q[0] = d
		}
		if b == f && e != i || h == f && e != c {
			q[2] = f
		}
		if d == h {
			r[0] = d
		}
		if d == h && e != i || h == f && e != g {
			r[1] = h
		}
		if h == f {
			r[2] = f
		}
	}
}
