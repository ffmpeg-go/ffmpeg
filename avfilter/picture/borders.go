// filter that fills the borders of a picture
// Copyright (c) 2017 Paul B Mahol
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

// Ported to Go from libavfilter/vf_fillborders.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// borderMode selects the contents of the borders.
type borderMode int

const (
	borderSmear   borderMode = iota // Repeat the nearest value.
	borderMirror                    // Reflect the picture. The nearest value is also in the border.
	borderFixed                     // Use one color.
	borderReflect                   // Reflect the picture without the nearest value.
	borderWrap                      // Repeat the picture from the opposite side.
	borderFade                      // Change slowly from the picture to one color.
	borderMargins                   // Make each row above and below the picture from the row next to it, with a small blur.
)

func init() {
	modes := map[string]borderMode{
		"smear": borderSmear, "mirror": borderMirror, "fixed": borderFixed, "reflect": borderReflect, "wrap": borderWrap, "fade": borderFade,
		"margins": borderMargins, "0": borderSmear, "1": borderMirror, "2": borderFixed, "3": borderReflect, "4": borderWrap, "5": borderFade,
		"6": borderMargins,
	}
	avfilter.Register(&avfilter.Descriptor{
		Name: "fillborders", Description: "Fill borders of the input video.",
		Commands: avfilter.AllOptions,
		Options:  []string{"left", "right", "top", "bottom", "mode", "color"},
		Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			size := func(name string) int { return o.Int(name, 0, 0, math.MaxInt32) }
			return &fillBorders{
				FormatFilter: pixels.NewFormatFilter(c, blurFormats), mode: avutil.Choice(o, "mode", borderSmear, modes),
				columns: border{size("left"), size("right")}, rows: border{size("top"), size("bottom")},
				color: avutil.Option(o, "color", [4]uint8{3: 255}, avutil.ParseColor),
			}, nil
		},
	})
}

// border has the sizes of the two borders in one direction.
type border struct{ before, after int }

// fits tells if a picture is large enough for the borders.
//
// Parameters:
//   - size: the size of the picture.
//   - extra: the number of values that are necessary in addition to a copy of a border.
func (b border) fits(size, extra int) bool {
	largest := max(b.before, b.after)
	return size >= b.before+b.after && size > largest && size >= 2*largest+extra
}

// source returns the position of the value for a position in a border.
//
// Parameters:
//   - mode: a mode that copies values.
//   - at: the position. It is not in the picture between the borders.
//   - size: the size of the picture.
func (b border) source(mode borderMode, at, size int) int {
	inside := size - b.before - b.after
	// The nearest value in the picture is next to the edge.
	edge, nearest := b.before, b.before
	if at >= b.before {
		edge, nearest = size-b.after, size-b.after-1
	}
	switch {
	case mode == borderMirror:
		return 2*edge - 1 - at
	case mode == borderReflect:
		return 2*nearest - at
	case mode == borderWrap && at < edge:
		return at + inside
	case mode == borderWrap:
		return at - inside
	}
	return nearest
}

// positions returns all positions in the borders. The order is important, because a source can also be in a border.
//
// Parameters:
//   - size: the size of the picture.
func (b border) positions(size int) []int {
	list := make([]int, 0, b.before+b.after)
	for i := range size {
		if i < b.before || i >= size-b.after {
			list = append(list, i)
		}
	}
	return list
}

// fillBorders replaces the values near the edges of a picture.
type fillBorders struct {
	pixels.FormatFilter
	mode          borderMode
	columns, rows border
	color         [4]uint8 // The color in RGB.
	fill          [4]uint8 // The value for each plane.
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (f *fillBorders) ConfigureInput(in *avfilter.Link) error {
	extra := 0
	if f.mode == borderReflect {
		extra = 1
	}
	if !f.columns.fits(in.Width, extra) || !f.rows.fits(in.Height, extra) {
		return errors.New("the borders are too large for the picture")
	}
	r, g, b := int(f.color[0]), int(f.color[1]), int(f.color[2])
	if in.PixelFormat.Descriptor().Flags&avutil.PixelRGB != 0 {
		f.fill = [4]uint8{f.color[1], f.color[2], f.color[0], f.color[3]}
	} else {
		// This is the conversion to BT.601 with integers.
		f.fill = [4]uint8{
			uint8((263*r + 516*g + 100*b + 512 + 16<<10) >> 10), uint8((-152*r-298*g+450*b+511)>>10 + 128),
			uint8((450*r-377*g-73*b+511)>>10 + 128), f.color[3],
		}
	}
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (f *fillBorders) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Edit(f.Context, frame, func(frame *avutil.Frame) {
		d := frame.PixelFormat.Descriptor()
		for plane := range d.Planes() {
			columns, rows := f.columns, f.rows
			if plane == 1 || plane == 2 {
				columns = border{columns.before >> d.ChromaShiftX, columns.after >> d.ChromaShiftX}
				rows = border{rows.before >> d.ChromaShiftY, rows.after >> d.ChromaShiftY}
			}
			if depth := d.Component[0].Depth; depth > 8 {
				fillPlane[uint16](f, frame, plane, columns, rows, int(f.fill[plane])<<(depth-8), depth)
			} else {
				fillPlane[uint8](f, frame, plane, columns, rows, int(f.fill[plane]), depth)
			}
		}
	})
}

// fillPlane fills the borders of a plane.
//
// Parameters:
//   - f: the filter.
//   - frame: the picture.
//   - plane: the index of the plane.
//   - columns, rows: the sizes of the borders in this plane.
//   - fill: the value for the modes with a color.
//   - depth: the number of bits in a value.
func fillPlane[T uint8 | uint16](f *fillBorders, frame *avutil.Frame, plane int, columns, rows border, fill, depth int) {
	width, height := pixels.PlaneSize(frame, plane)
	row := func(y int) []T { return pixels.PlaneRow[T](frame, plane, y, width) }
	end, bottom := width-columns.after, height-rows.after
	switch f.mode {
	case borderFade:
		fadeBorders(row, height, columns, rows, fill, depth)
		return
	case borderFixed:
		for y := range height {
			line := row(y)
			if y < rows.before || y >= bottom {
				fillRow(line, T(fill))
				continue
			}
			fillRow(line[:columns.before], T(fill))
			fillRow(line[end:], T(fill))
		}
		return
	}

	horizontal := f.mode
	if f.mode == borderMargins {
		horizontal = borderSmear
	}
	to := columns.positions(width)
	from := make([]int, len(to))
	for i, x := range to {
		from[i] = columns.source(horizontal, x, width)
	}
	for y := rows.before; y < bottom; y++ {
		line := row(y)
		for i, x := range to {
			line[x] = line[from[i]]
		}
	}
	if f.mode != borderMargins {
		for _, y := range rows.positions(height) {
			copy(row(y), row(rows.source(f.mode, y, height)))
		}
		return
	}
	for y := rows.before - 1; y >= 0; y-- {
		blurMargin(row(y), row(y+1))
	}
	for y := bottom; y < height; y++ {
		blurMargin(row(y), row(y-1))
	}
}

// fillRow gives all values the same value.
//
// Parameters:
//   - row: the values.
//   - v: the new value.
func fillRow[T uint8 | uint16](row []T, v T) {
	for x := range row {
		row[x] = v
	}
}

// blurMargin calculates a row in a margin. The last 8 values are a copy.
//
// Parameters:
//   - dst: receives the row.
//   - src: the row next to it.
func blurMargin[T uint8 | uint16](dst, src []T) {
	copy(dst, src)
	for x := 1; x < len(dst)-8; x++ {
		dst[x] = T((3*int(src[x-1]) + 2*int(src[x]) + 3*int(src[x+1]) + 4) >> 3)
	}
}

// fadeBorders mixes the values near the edges with one value.
//
// Parameters:
//   - row: returns a row of the plane.
//   - height: the number of rows.
//   - columns, rows: the sizes of the borders.
//   - fill: the value at the edges.
//   - depth: the number of bits in a value.
func fadeBorders[T uint8 | uint16](row func(y int) []T, height int, columns, rows border, fill, depth int) {
	fade := func(values []T, part, size int) {
		added := fill << depth * part / size
		for x, v := range values {
			values[x] = T((added + int(v)<<depth*(size-part)/size) >> depth)
		}
	}
	for y := range height {
		line := row(y)
		if y < rows.before {
			fade(line, rows.before-y, rows.before)
		}
		if i := y - (height - rows.after); i >= 0 {
			fade(line, i, rows.after)
		}
		for x := range columns.before {
			fade(line[x:][:1], columns.before-x, columns.before)
		}
		for x := range columns.after {
			fade(line[len(line)-columns.after+x:][:1], x, columns.after)
		}
	}
}
