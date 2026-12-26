// Graph of two color components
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

// Ported to Go from libavfilter/vf_vectorscope.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "vectorscope", Description: "Video vectorscope.",
		Commands: avfilter.Except("mode", "x", "y", "graticule", "lthreshold", "hthreshold", "colorspace"),
		Options:  []string{"mode", "x", "y", "intensity", "envelope", "graticule", "opacity", "flags", "bgopacity", "lthreshold", "hthreshold", "colorspace", "tint0", "tint1"},
		Aliases: map[string]string{
			"m": "mode", "i": "intensity", "e": "envelope", "g": "graticule", "o": "opacity", "f": "flags", "b": "bgopacity", "l": "lthreshold",
			"h": "hthreshold", "c": "colorspace", "t0": "tint0", "t1": "tint1",
		},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			number := func(name string, value, low float64) float32 { return float32(o.Float(name, value, low, 1)) }
			v := &vectorscope{
				mode: avutil.Choice(o, "mode", scopeTint, map[string]scopeMode{
					"gray": scopeTint, "tint": scopeTint, "color": scopeColor, "color2": scopeColor2, "color3": scopeColor3, "color4": scopeColor4,
					"color5": scopeColor5, "0": scopeTint, "1": scopeColor, "2": scopeColor2, "3": scopeColor3, "4": scopeColor4, "5": scopeColor5,
				}),
				x: o.Int("x", 1, 0, 2), y: o.Int("y", 2, 0, 2), intensity: number("intensity", 0.004, 0),
				envelope:  o.NamedInt("envelope", 0, 0, 3, scopeEnvelopes),
				graticule: o.NamedInt("graticule", 0, 0, 3, map[string]int{"none": 0, "green": graticuleGreen, "color": graticuleColor, "invert": graticuleInvert}),
				opacity:   number("opacity", 0.75, 0), background: number("bgopacity", 0.3, 0),
				marks: avutil.Flags(o, "flags", markNames, map[string]scopeMarks{"white": markWhite, "black": markBlack, "name": markNames}),
				low:   number("lthreshold", 0, 0), high: number("hthreshold", 1, 0),
				standard: o.NamedInt("colorspace", 0, 0, 2, map[string]int{"auto": 0, "601": 1, "709": 2}),
				tint:     [2]float32{number("tint0", 0, -1), number("tint1", 0, -1)},
			}
			v.scopeFormats = scopeFormats{c, "yuva444p yuv444p yuvj444p yuv444p9 yuv444p10 yuva444p9 yuva444p10 yuva444p12 yuv444p12 " +
				"gbrap gbrp gbrp9 gbrp10 gbrap10 gbrp12 gbrap12"}
			if v.x+v.y == 3 && v.x != v.y {
				v.inputs = histogramInputs[:len(histogramInputs)-len(" gray")]
			}
			return v, nil
		},
	})
}

// scopeMode tells which color a position in a [vectorscope] has.
type scopeMode int

const (
	scopeTint   scopeMode = iota // The brightness is the number of pixels.
	scopeColor                   // The number of pixels changes the third component. The background shows the colors.
	scopeColor2                  // The colors have a constant brightness.
	scopeColor3                  // The brightness is the number of pixels, and the position gives the color.
	scopeColor4                  // The third component is the largest value in the input.
	scopeColor5                  // This is the same as scopeColor, but the background is darker at the borders.
)

// scopeMarks are optional marks in the graticule.
type scopeMarks int

const (
	markWhite scopeMarks = 1 << iota
	markBlack
	markNames
)

// These are the types of a graticule that is not "none".
const (
	graticuleGreen = iota + 1
	graticuleColor
	graticuleInvert
)

// vectorscope shows how many pixels have each combination of two components.
type vectorscope struct {
	scopeFormats
	mode                                      scopeMode
	x, y                                      int // The planes for the two directions.
	envelope, graticule, standard             int
	marks                                     scopeMarks
	intensity, opacity, background, low, high float32
	tint                                      [2]float32

	third       int    // The plane of the third component.
	size        int    // The number of different values.
	least, most int    // The limits for the third component.
	peak        []bool // The positions that had a pixel until now.
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (v *vectorscope) ConfigureInput(in *avfilter.Link) error {
	d := in.PixelFormat.Descriptor()
	v.size = 1 << d.Component[0].Depth
	largest := float32(v.size - 1)
	v.least, v.most = int(v.low*largest), int(v.high*largest)
	if v.least > v.most {
		return errors.New("low threshold should be less than high threshold")
	}
	v.third = 0
	if v.x != v.y && (v.mode != scopeTint || d.Flags&avutil.PixelRGB != 0) {
		v.third = 3 - v.x - v.y
	}
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (v *vectorscope) ConfigureOutput(out *avfilter.Link) error {
	out.Width, out.Height, out.SampleAspect = v.size, v.size, avutil.Rational{Num: 1, Den: 1}
	v.peak = make([]bool, v.size*v.size)
	return nil
}

// Succeed implements [avfilter.Successor].
func (v *vectorscope) Succeed(previous avfilter.Filter) {
	v.peak = previous.(*vectorscope).peak
}

// FilterFrame implements [avfilter.FrameFilter].
func (v *vectorscope) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Draw(v.context, frame, func(out *avutil.Frame) {
		out.SampleAspect = v.context.Outputs[0].SampleAspect
		if v.size > 256 {
			drawVectorscope[uint16](v, frame, out)
		} else {
			drawVectorscope[uint8](v, frame, out)
		}
	})
}

// drawVectorscope draws the graph for one picture.
//
// Parameters:
//   - v: the filter.
//   - in, out: the picture and the graph.
func drawVectorscope[T uint8 | uint16](v *vectorscope, in, out *avutil.Frame) {
	c := newCanvas[T](out, true)
	isRGB := in.PixelFormat.Descriptor().Flags&avutil.PixelRGB != 0
	background := [4]T{3: T(v.background * float32(v.size-1))}
	// FFmpeg uses the background of YUV for the RGB formats with alpha and more than 8 bits.
	if !isRGB || v.size > 256 && len(c.planes) == 4 {
		background[1], background[2] = T(v.size/2), T(v.size/2)
	}
	if v.mode == scopeColor || v.mode == scopeColor5 {
		background[v.third] = 0
	}
	c.clear(background)
	countPairs(v, in, c, isRGB)

	level := 0 // The plane that shows where the graph has pixels.
	if v.mode == scopeColor || isRGB {
		level = v.third
	}
	if v.envelope&envelopePeak != 0 {
		for y := range v.size {
			for x, value := range c.planes[level][c.index(0, y):][:v.size] {
				if value != 0 {
					v.peak[y*v.size+x] = true
				}
			}
		}
	}
	if v.envelope&envelopeInstant != 0 {
		plane := c.planes[level]
		markBorder(v, c, plane, func(x, y int) bool { return plane[c.index(x, y)] != 0 })
	}
	if v.envelope&envelopePeak != 0 {
		markBorder(v, c, c.planes[level], func(x, y int) bool { return v.peak[y*v.size+x] })
	}
	paintVectorscope(v, c, isRGB)
	if v.graticule != 0 && !isRGB {
		drawTargets(v, c, in.Color.Space)
	}
}

// countPairs adds the pixels of a picture to the graph.
//
// Parameters:
//   - v: the filter.
//   - in: the picture.
//   - c: the graph.
//   - isRGB: the picture is RGB.
func countPairs[T uint8 | uint16](v *vectorscope, in *avutil.Frame, c *canvas[T], isRGB bool) {
	largest, middle := v.size-1, v.size/2
	intensity := int(v.intensity * float32(largest))
	dstX, dstY, dst := c.planes[v.x], c.planes[v.y], c.planes[v.third]
	width, _ := pixels.PlaneSize(in, v.x)
	_, height := pixels.PlaneSize(in, v.y)
	shiftX, shiftY := 0, 0
	if v.mode == scopeColor4 {
		// This mode uses all values of the third component.
		d := in.PixelFormat.Descriptor()
		width, height, shiftX, shiftY = in.Width, in.Height, d.ChromaShiftX, d.ChromaShiftY
	}
	for row := range height {
		rowX := pixels.PlaneRow[T](in, v.x, row>>shiftY, (width-1)>>shiftX+1)
		rowY := pixels.PlaneRow[T](in, v.y, row>>shiftY, (width-1)>>shiftX+1)
		for i, value := range pixels.PlaneRow[T](in, v.third, row, width) {
			z := int(value)
			if z < v.least || z > v.most {
				continue
			}
			x, y := min(int(rowX[i>>shiftX]), largest), min(int(rowY[i>>shiftX]), largest)
			at := c.index(x, y)
			switch v.mode {
			case scopeTint, scopeColor, scopeColor5:
				dst[at] = T(min(int(dst[at])+intensity, largest))
				continue
			case scopeColor2:
				if dst[at] == 0 && isRGB {
					dst[at] = T(min(x+y, largest))
				} else if dst[at] == 0 {
					dst[at] = T(distance(x, middle) + distance(y, middle))
				}
			case scopeColor3:
				dst[at] = T(min(int(dst[at])+intensity, largest))
			case scopeColor4:
				dst[at] = max(value, dst[at])
			}
			dstX[at], dstY[at] = T(x), T(y)
		}
	}
}

// markBorder gives the largest value to each pixel of an area that has a pixel outside of the area next to it.
//
// Parameters:
//   - v: the filter.
//   - c: the graph.
//   - plane: the plane to change.
//   - inside: tells if a pixel is in the area.
func markBorder[T uint8 | uint16](v *vectorscope, c *canvas[T], plane []T, inside func(x, y int) bool) {
	last := v.size - 1
	for y := range v.size {
		for x := range v.size {
			if inside(x, y) && (x == 0 || y == 0 || x == last || y == last ||
				!inside(x-1, y) || !inside(x+1, y) || !inside(x, y-1) || !inside(x, y+1)) {
				plane[c.index(x, y)] = T(last)
			}
		}
	}
}

// paintVectorscope sets the alpha and the colors that do not come from the pixels.
//
// Parameters:
//   - v: the filter.
//   - c: the graph.
//   - isRGB: the graph is RGB.
func paintVectorscope[T uint8 | uint16](v *vectorscope, c *canvas[T], isRGB bool) {
	largest, middle := v.size-1, v.size/2
	var tint [2]T
	for i, t := range v.tint {
		tint[i] = T(float32(0.5*(t+1)) * float32(largest))
	}
	dst := c.planes[v.third]
	for y := range v.size {
		for x := range v.size {
			at := c.index(x, y)
			value := dst[at]
			if value != 0 && len(c.planes) > 3 {
				c.planes[3][at] = T(largest)
			}
			switch {
			case v.mode == scopeTint && value != 0 && !isRGB:
				if int(tint[0]) != middle || int(tint[1]) != middle {
					c.planes[1][at], c.planes[2][at] = tint[0], tint[1]
				}
			case v.mode == scopeTint && value != 0:
				for i, plane := range [2]int{v.x, v.y} {
					level := float32(dst[at]) // The plane can be the same.
					c.planes[plane][at] = T(min(max(int(level+float32(level*v.tint[i])), 0), largest))
				}
			case v.mode == scopeColor && value == 0:
				c.planes[v.x][at], c.planes[v.y][at] = T(x), T(y)
				dst[at] = T(middle)
			case v.mode == scopeColor5 && value == 0:
				c.planes[v.x][at], c.planes[v.y][at] = T(x), T(y)
				dst[at] = T(float64(float64(middle)*math.Sqrt2) - math.Hypot(float64(y-middle), float64(x-middle)))
			}
		}
	}
}

// scopeTargets are the colors of the test pictures for BT.601 and for BT.709, with 8 bits: 100% red, blue, cyan, yellow, green and
// magenta, then 6 colors with 75%, white and black.
var scopeTargets = [2][14][3]int{
	{
		{81, 90, 240}, {41, 240, 110}, {170, 166, 16}, {210, 16, 146}, {145, 54, 34}, {106, 202, 222}, {162, 44, 142}, {131, 156, 44},
		{112, 72, 58}, {84, 184, 198}, {65, 100, 212}, {35, 212, 114}, {235, 128, 128}, {16, 128, 128},
	},
	{
		{63, 102, 240}, {32, 240, 118}, {188, 154, 16}, {219, 16, 138}, {173, 42, 26}, {78, 214, 230}, {28, 212, 120}, {51, 109, 212},
		{63, 193, 204}, {133, 63, 52}, {145, 147, 44}, {168, 44, 136}, {235, 128, 128}, {16, 128, 128},
	},
}

// scopeNames are the names of the first colors in [scopeTargets].
var scopeNames = [...]string{"R", "B", "Cy", "Yl", "G", "Mg"}

// drawTargets draws the graticule.
//
// Parameters:
//   - v: the filter.
//   - c: the graph.
//   - space: the color space of the picture.
func drawTargets[T uint8 | uint16](v *vectorscope, c *canvas[T], space avutil.ColorSpace) {
	standard := v.standard - 1
	if v.standard == 0 {
		standard = 1 - bit(space == avutil.SpaceSMPTE170M || space == avutil.SpaceBT470BG)
	}
	unit, largest := v.size/256, v.size-1
	k := ink[T]{opacity: v.opacity, invert: v.graticule == graticuleInvert}
	// If two of the planes are the same, FFmpeg draws the marks two times on that plane.
	planes := []int{v.third, v.x, v.y, 3}
	if v.graticule == graticuleGreen {
		planes = []int{0, 1, 2, 3}
	}
	planes = planes[:len(c.planes)]
	// target prepares the ink for a color, and returns the position of the color.
	target := func(index int) (x, y int) {
		color := &scopeTargets[standard][index]
		switch v.graticule {
		case graticuleGreen:
			k.color = [4]T{T(128 * unit), 0, 0, T(largest)}
		case graticuleInvert:
			k.color = [4]T{T(largest), T(largest), T(largest), T(largest)}
		case graticuleColor:
			k.color = [4]T{3: T(largest)}
			for _, p := range planes[:3] {
				k.color[p] = T(color[p] * unit)
			}
		}
		return color[v.x] * unit, color[v.y] * unit
	}
	for i := range scopeTargets[standard] {
		if i == 12 && v.marks&markWhite == 0 || i == 13 && v.marks&markBlack == 0 {
			continue
		}
		x, y := target(i)
		for j, p := range planes {
			own := k
			// FFmpeg inverts alpha only with 8 bits.
			own.invert = k.invert && (p < 3 || v.size == 256)
			if j == 0 && i == 13 && v.size == 256 && v.graticule == graticuleColor {
				own.color[p] = T(scopeTargets[standard][12][p]) // FFmpeg uses the value of white here.
			}
			drawCorners(c, &own, p, x, y)
		}
	}
	if v.marks&markNames == 0 {
		return
	}
	for i, name := range scopeNames {
		x, y := target(i)
		// near moves the text to the outer side of the mark.
		near := func(position int) int {
			if position > largest/2+bit(v.size == 256) {
				position += 8
			} else {
				position -= 14
			}
			return min(max(position, 0), v.size-9)
		}
		c.text(&k, near(x), near(y), name, false)
	}
}

// drawCorners draws the four corners of a rectangle on one plane.
//
// Parameters:
//   - c: the graph.
//   - k: the ink.
//   - plane: the index of the plane.
//   - x, y: the center of the rectangle.
func drawCorners[T uint8 | uint16](c *canvas[T], k *ink[T], plane, x, y int) {
	for _, corner := range [...][2]int{{3, 2}, {3, 3}, {2, 3}} {
		for _, dx := range [2]int{-corner[0], corner[0]} {
			for _, dy := range [2]int{-corner[1], corner[1]} {
				k.dot(&c.planes[plane][c.index(x+dx, y+dy)], plane)
			}
		}
	}
}
