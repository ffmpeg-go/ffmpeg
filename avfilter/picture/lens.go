// filter that corrects the distortion of a lens
// Copyright (c) 2007 Richard Spindler (author of frei0r plugin from which this was derived)
// Copyright (c) 2014 Daniel Oberhoff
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

// Ported to Go from libavfilter/vf_lenscorrection.c in FFmpeg 9.1.

package picture

import (
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "lenscorrection", Description: "Rectify the image by correcting for lens distortion.", Options: []string{"cx", "cy", "k1", "k2", "i", "fc"},
		Commands: avfilter.AllOptions,
		Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			l := &lens{
				FormatFilter: pixels.NewFormatFilter(c, blurFormats),
				centerX:      o.Float("cx", 0.5, 0, 1), centerY: o.Float("cy", 0.5, 0, 1),
				second: o.Float("k1", 0, -1, 1), fourth: o.Float("k2", 0, -1, 1),
				smooth: o.NamedInt("i", 0, 0, 64, map[string]int{"nearest": 0, "bilinear": 1}) != 0,
			}
			l.empty = avutil.Option(o, "fc", [4]uint8{}, avutil.ParseColor)
			return l, nil
		},
	})
}

// lens moves the pixels along the lines through the center. The distance is a polynomial of the distance to the center.
type lens struct {
	pixels.FormatFilter
	centerX, centerY float64
	second, fourth   float64 // The factors for the second and the fourth power of the distance.
	smooth           bool    // Calculate each value from the 4 values around its position.
	empty            [4]uint8
	planes           []lensPlane
}

// lensUnit is the number 1 in the positions with fractions.
const lensUnit = 1 << 24

// lensPlane has the constants for one plane.
type lensPlane struct {
	width, height    int
	centerX, centerY int
	fill             int // The value of the areas outside the input.

	// scales has a factor for each value. The product of the factor and the distance to the center is the distance of the source to
	// the center.
	scales []int32
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (l *lens) ConfigureInput(in *avfilter.Link) error {
	d := in.PixelFormat.Descriptor()
	colors := l.empty
	if d.Flags&avutil.PixelRGB == 0 {
		colors = limitedBT709(colors)
	}
	l.planes = make([]lensPlane, d.Planes())
	for i, c := range d.Component[:d.Components] {
		width, height := in.Width, in.Height
		if i == 1 || i == 2 {
			width, height = (width+1<<d.ChromaShiftX-1)>>d.ChromaShiftX, (height+1<<d.ChromaShiftY-1)>>d.ChromaShiftY
		}
		p := lensPlane{width: width, height: height, centerX: int(l.centerX * float64(width)), centerY: int(l.centerY * float64(height))}
		p.fill = int(colors[i]) << (c.Depth - 8)
		p.calculate(int64(l.second*lensUnit), int64(l.fourth*lensUnit))
		l.planes[c.Plane] = p
	}
	return nil
}

// limitedBT709 converts a color from RGB to YCbCr. It does not change alpha.
//
// Parameters:
//   - rgba: the color.
func limitedBT709(rgba [4]uint8) [4]uint8 {
	const half = 1 << 9
	fixed := func(v float64) int { return int(float64(v*(1<<10)) + 0.5) }
	luma, chroma := func(v float64) int { return fixed(v * 219 / 255) }, func(v float64) int { return fixed(v * 224 / 255) }
	r, g, b := int(rgba[0]), int(rgba[1]), int(rgba[2])
	return [4]uint8{
		uint8((luma(0.2126)*r + luma(0.7152)*g + luma(0.0722)*b + half + 16<<10) >> 10),
		uint8((-chroma(0.11457)*r-chroma(0.38543)*g+chroma(0.5)*b+half-1)>>10 + 128),
		uint8((chroma(0.5)*r-chroma(0.45415)*g-chroma(0.04585)*b+half-1)>>10 + 128),
		rgba[3],
	}
}

// calculate makes the table of the factors.
//
// Parameters:
//   - second, fourth: the factors of the polynomial in the unit [lensUnit].
func (p *lensPlane) calculate(second, fourth int64) {
	p.scales = make([]int32, p.width*p.height)
	inverse := (int64(4) << 60) / int64(p.width*p.width+p.height*p.height)
	for y := range p.height {
		offY := y - p.centerY
		for x := range p.width {
			offX := x - p.centerX
			square := (int64(offX*offX+offY*offY)*inverse + 1<<31) >> 32
			power := (square*square + 1<<27) >> 28
			p.scales[y*p.width+x] = int32((square*second + power*fourth + 1<<27 + 1<<52) >> 28)
		}
	}
}

// FilterFrame implements [avfilter.FrameFilter].
func (l *lens) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Draw(l.Context, frame, func(out *avutil.Frame) {
		depth := frame.PixelFormat.Descriptor().Component[0].Depth
		for i := range l.planes {
			if depth > 8 {
				bendPlane[uint16](&l.planes[i], out, frame, i, depth, l.smooth)
			} else {
				bendPlane[uint8](&l.planes[i], out, frame, i, depth, l.smooth)
			}
		}
	})
}

// bendPlane moves the values of a plane.
//
// Parameters:
//   - p: the constants of the plane.
//   - out: receives the plane.
//   - in: the input.
//   - plane: the index of the plane.
//   - depth: the number of bits in a value.
//   - smooth: refer to [lens].
func bendPlane[T uint8 | uint16](p *lensPlane, out, in *avutil.Frame, plane, depth int, smooth bool) {
	rows := make([][]T, p.height)
	for y := range rows {
		rows[y] = pixels.PlaneRow[T](in, plane, y, p.width)
	}
	const most = lensUnit - 1
	// fraction returns the part of a distance after the integer part.
	fraction := func(distance int64) uint64 {
		if distance >= 0 {
			return uint64(distance+lensUnit/2) & most
		}
		return most - uint64(lensUnit/2-distance)&most
	}
	limit := uint64(1)<<depth - 1
	for y := range p.height {
		dst := pixels.PlaneRow[T](out, plane, y, p.width)
		scales := p.scales[y*p.width:][:p.width]
		for x := range dst {
			distanceX, distanceY := int64(scales[x])*int64(x-p.centerX), int64(scales[x])*int64(y-p.centerY)
			column, row := p.centerX+int((distanceX+lensUnit/2)>>24), p.centerY+int((distanceY+lensUnit/2)>>24)
			if uint(column) >= uint(p.width) || uint(row) >= uint(p.height) {
				dst[x] = T(p.fill)
				continue
			}
			above := rows[row]
			if !smooth {
				dst[x] = above[column]
				continue
			}
			below, next := rows[min(row+1, p.height-1)], min(column+1, p.width-1)
			partX, partY := fraction(distanceX), fraction(distanceY)
			sum := (most-partX)*(most-partY)*uint64(above[column]) + partX*(most-partY)*uint64(above[next]) +
				(most-partX)*partY*uint64(below[column]) + partX*partY*uint64(below[next])
			dst[x] = T(min((sum+1<<47)>>48, limit))
		}
	}
}
