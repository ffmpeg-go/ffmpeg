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
	"github.com/ffmpeg-go/ffmpeg/avfilter"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "epx", Description: "Scale the input using EPX algorithm.", Options: []string{"n"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &epx{pixels.NewFormatFilter(c, "rgba bgra argb abgr"), o.Int("n", 3, 2, 3)}, nil
		},
	})
}

// epx replaces each pixel with 2x2 or 3x3 pixels. The color of a corner changes if the two pixels adjacent to it are equal.
type epx struct {
	pixels.FormatFilter
	factor int
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (e *epx) ConfigureOutput(out *avfilter.Link) error {
	in := e.Context.Inputs[0]
	out.Width, out.Height = in.Width*e.factor, in.Height*e.factor
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (e *epx) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Draw(e.Context, frame, func(out *avutil.Frame) {
		src, dst := pixels.PlaneRows(frame)[0], pixels.PlaneRows(out)[0]
		row := func(y int) []uint32 { return avutil.View[uint32](src.Row(min(max(y, 0), frame.Height-1))) }
		var rows [3][]uint32
		for y := range frame.Height {
			for i := range e.factor {
				rows[i] = avutil.View[uint32](dst.Row(y*e.factor + i))
			}
			if e.factor == 2 {
				enlarge2(rows[0], rows[1], row(y-1), row(y), row(y+1))
			} else {
				enlarge3(rows, row(y-1), row(y), row(y+1))
			}
		}
	})
}

// enlarge2 makes two rows of the output.
//
// Parameters:
//   - first, second: receive the rows.
//   - above, row, below: the row of the input and the adjacent rows.
func enlarge2(first, second, above, row, below []uint32) {
	for x, e := range row {
		b, h := above[x], below[x]
		d, f := row[max(x-1, 0)], row[min(x+1, len(row)-1)]
		p, q := first[2*x:][:2], second[2*x:][:2]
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
func enlarge3(dst [3][]uint32, above, row, below []uint32) {
	for x, e := range row {
		p, q, r := dst[0][3*x:][:3], dst[1][3*x:][:3], dst[2][3*x:][:3]
		p[0], p[1], p[2], q[0], q[1], q[2], r[0], r[1], r[2] = e, e, e, e, e, e, e, e, e
		left, right := max(x-1, 0), min(x+1, len(row)-1)
		b, d, f, h := above[x], row[left], row[right], below[x]
		if b == h || d == f {
			continue
		}
		a, c, g, i := above[left], above[right], below[left], below[right]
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
