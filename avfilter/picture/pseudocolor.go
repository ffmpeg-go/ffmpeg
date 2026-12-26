// filter that selects the colors of a picture with the values of one plane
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

// Ported to Go from libavfilter/vf_pseudocolor.c in FFmpeg 9.1.

package picture

import (
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	names := map[string]int{"none": -1}
	for i, preset := range colorPresets {
		names[preset.name] = i
	}
	avfilter.Register(&avfilter.Descriptor{
		Name: "pseudocolor", Description: "Make pseudocolored video frames.",
		Commands: avfilter.AllOptions,
		Options:  []string{"c0", "c1", "c2", "c3", "index", "preset", "opacity"}, Aliases: map[string]string{"i": "index", "p": "preset"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			p := &pseudoColor{
				FormatFilter: pixels.NewFormatFilter(c, "gray gray9 gray10 gray12 gray14 gray16 yuv420p yuva420p yuv422p yuva422p yuv444p yuva444p "+
					"yuv422p9 yuv420p9 yuv444p9 yuv420p10 yuv422p10 yuv444p10 yuv420p12 yuv422p12 yuv444p12 yuv420p14 yuv422p14 yuv444p14 "+
					"yuv420p16 yuv422p16 yuv444p16 gbrap14 "+pixels.YUVAlphaFormats16+planarRGB),
				index: o.Int("index", 0, 0, 3), preset: o.NamedInt("preset", -1, -1, len(colorPresets)-1, names),
				opacity: float32(o.Float("opacity", 1, 0, 1)),
			}
			for i := range p.texts {
				p.texts[i] = o.String(fmt.Sprintf("c%d", i), "val")
			}
			return p, nil
		},
	})
}

// pseudoColor selects the new value of all components with the value of one component.
type pseudoColor struct {
	pixels.FormatFilter
	texts   [4]string // The expression for each plane.
	index   int       // The plane that selects the values.
	preset  int       // The index in colorPresets, or -1 to use the expressions.
	opacity float32
	tables  [4][]int32 // The new values of each plane. The filter does not use a value that is out of the range.
}

// The variables of the expressions. The order must be the same as in pseudoColorNames.
const (
	pseudoColorWidth = iota
	pseudoColorHeight
	pseudoColorValue
	pseudoColorLowest
	pseudoColorHighest = pseudoColorLowest + 4
)

var pseudoColorNames = []string{"w", "h", "val", "ymin", "umin", "vmin", "amin", "ymax", "umax", "vmax", "amax"}

// ConfigureInput implements [avfilter.InputConfigurer]. It calculates the tables.
func (p *pseudoColor) ConfigureInput(in *avfilter.Link) error {
	d := in.PixelFormat.Descriptor()
	planes := d.Planes()
	if p.index >= planes {
		return fmt.Errorf("the pixel format %s does not have a plane %d", d.Name, p.index)
	}
	limit := 1<<d.Component[0].Depth - 1
	for i := range planes {
		p.tables[i] = make([]int32, limit+1)
	}
	if p.preset >= 0 {
		colorPresets[p.preset].fill(p.tables[:planes], d.Flags&avutil.PixelRGB != 0)
		return nil
	}
	unit := float64(int(1) << (d.Component[0].Depth - 8))
	values := []float64{float64(in.Width), float64(in.Height), 0, 16 * unit, 16 * unit, 16 * unit, 0, 235 * unit, 240 * unit, 240 * unit, float64(limit)}
	for i := range planes {
		expression, err := eval.Parse(p.texts[i], pseudoColorNames)
		if err != nil {
			return err
		}
		for v := range p.tables[i] {
			values[pseudoColorValue] = float64(v)
			result := expression.Eval(values)
			if math.IsNaN(result) {
				return fmt.Errorf("the result of %q for the value %d of plane %d is not a number", p.texts[i], v, i)
			}
			p.tables[i][v] = pixels.ToInt32(float64(float32(result)))
		}
	}
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (p *pseudoColor) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Replace(p.Context, frame, func(out *avutil.Frame) {
		for plane := range out.PixelFormat.Descriptor().Planes() {
			if out.PixelFormat.Descriptor().Component[0].Depth > 8 {
				colorPlane[uint16](p, out, frame, plane)
			} else {
				colorPlane[uint8](p, out, frame, plane)
			}
		}
	})
}

// colorPlane calculates a plane.
//
// Parameters:
//   - p: the filter.
//   - out: the output. It has the pixels of the input.
//   - in: the input.
//   - plane: the index of the plane.
func colorPlane[T uint8 | uint16](p *pseudoColor, out, in *avutil.Frame, plane int) {
	d := in.PixelFormat.Descriptor()
	var right, down [4]int
	right[1], down[1] = d.ChromaShiftX, d.ChromaShiftY
	right[2], down[2] = right[1], down[1]
	width, height := pixels.PlaneSize(in, plane)
	indexWidth, _ := pixels.PlaneSize(in, p.index)
	table := p.tables[plane]
	for y := range height {
		dst := pixels.PlaneRow[T](out, plane, y, width)
		index := pixels.PlaneRow[T](in, p.index, y<<down[plane]>>down[p.index], indexWidth)
		if p.opacity == 1 && right[plane] == right[p.index] {
			for x, i := range index[:len(dst)] {
				if v := table[i]; uint32(v) < uint32(len(table)) {
					dst[x] = T(v)
				}
			}
			continue
		}
		for x, old := range dst {
			if v := table[index[x<<right[plane]>>right[p.index]]]; uint32(v) < uint32(len(table)) {
				dst[x] = T(float32(old) + float32((float32(v)-float32(old))*p.opacity))
			}
		}
	}
}

// colorPreset is a set of colors for the filter pseudocolor. It has a curve or a list of ranges.
type colorPreset struct {
	name   string
	curve  colorCurve
	isYUV  bool // The curve gives V, Y and U, and not red, green and blue.
	ranges []colorRange
}

// colorCurve returns the color for a position from 0 to 256. The values are red, green and blue from 0 to 1.
type colorCurve func(x float64) [3]float64

// colorRange gives all values below a limit the same color.
type colorRange struct {
	end   float64     // The limit, as a part of the number of values.
	color *[3]float32 // Red, green and blue. If it is nil, the filter does not change the pixels.
}

// These are the colors of the ranges.
var (
	purpleRange  = &[3]float32{0.5, 0, 0.5}
	redRange     = &[3]float32{1, 0, 0}
	cyanRange    = &[3]float32{0, 1, 1}
	yellowRange  = &[3]float32{1, 1, 0}
	pinkRange    = &[3]float32{0.8, 0.4, 0.8}
	coralRange   = &[3]float32{1, 0.3, 0.6}
	crimsonRange = &[3]float32{1, 0.2, 0.5}
)

// insideRange returns the ranges that show the values below and above an interval.
//
// Parameters:
//   - low, high: the limits of the interval, as a part of the number of values.
func insideRange(low, high float64) []colorRange {
	return []colorRange{{low, purpleRange}, {high, nil}, {1, redRange}}
}

// colorPresets are the sets of colors. The user can select them by their index.
var colorPresets = []colorPreset{
	{name: "magma", curve: colorCurves["magma"]},
	{name: "inferno", curve: colorCurves["inferno"]},
	{name: "plasma", curve: colorCurves["plasma"]},
	{name: "viridis", curve: colorCurves["viridis"]},
	{name: "turbo", curve: colorCurves["turbo"]},
	{name: "cividis", curve: colorCurves["cividis"]},
	{name: "range1", ranges: insideRange(16./256, 236./256)},
	{name: "range2", ranges: []colorRange{{16. / 256, purpleRange}, {22. / 256, cyanRange}, {226. / 256, nil}, {236. / 256, yellowRange}, {1, redRange}}},
	{name: "shadows", ranges: []colorRange{{32. / 256, pinkRange}, {1, nil}}},
	{name: "highlights", ranges: []colorRange{{214. / 256, nil}, {224. / 256, coralRange}, {1, crimsonRange}}},
	{name: "solar", curve: solarCurve},
	{name: "nominal", ranges: insideRange(4096./65536, 60161./65536)},
	{name: "preferred", ranges: insideRange(1280./65536, 62977./65536)},
	{name: "total", ranges: insideRange(256./65536, 65280./65536)},
	{name: "spectral", curve: colorCurves["spectral"]},
	{name: "cool", isYUV: true, curve: wave(
		func(x float64) float64 { return float64(0.25*libm.Sin(float64(2*x*math.Pi)-math.Pi)) + 0.5 },
		func(x float64) float64 { return float64(0.25*libm.Sin(2*x*math.Pi)) + 0.5 })},
	{name: "heat", isYUV: true, curve: wave(
		func(x float64) float64 { return float64(0.25*libm.Cos(float64(2*x*math.Pi)+math.Pi)) + 0.75 },
		func(x float64) float64 { return float64(0.25*libm.Sin(2*x*math.Pi)) + 0.5 })},
	{name: "fiery", isYUV: true, curve: wave(fallingWave, risingWave)},
	{name: "blues", isYUV: true, curve: wave(risingWave, fallingWave)},
	{name: "green", isYUV: true, curve: wave(risingWave, risingWave)},
	{name: "helix", isYUV: true, curve: wave(
		func(x float64) float64 { return 0.5 + float64(0.15*libm.Sin(float64(5*x*math.Pi)+math.Pi)) },
		func(x float64) float64 { return 0.5 + float64(0.15*libm.Cos(float64(6*x*math.Pi)+math.Pi/2)) })},
}

// fallingWave and risingWave are the parts of several curves. The range of x is 0 to 1.
func fallingWave(x float64) float64 { return 0.75 - float64(0.25*libm.Cos(2*x*math.Pi)) }
func risingWave(x float64) float64  { return 0.25 + float64(0.25*libm.Cos(2*x*math.Pi)) }

// wave makes a curve whose luma is a straight line.
//
// Parameters:
//   - v, u: calculate the chroma. The range of the parameter and of the result is 0 to 1.
func wave(v, u func(x float64) float64) colorCurve {
	return func(x float64) [3]float64 {
		x /= 256
		return [3]float64{v(x), x, u(x)}
	}
}

// solarCurve is the curve of the preset "solar". The three colors have the same wave at different positions.
func solarCurve(x float64) (color [3]float64) {
	for i, offset := range [3]float64{0, -9, 9} {
		angle := evaluate(&[8]float64{4: 0.000001983938313, -0.0007618323, 0.2, -math.Pi / 2}, x+offset)
		color[i] = float64(0.5*libm.Sin(angle)) + 0.5
	}
	return color
}

// polynomial makes a curve from three polynomials.
//
// Parameters:
//   - coefficients: the factors for red, green and blue. Refer to [evaluate].
func polynomial(coefficients [3][8]float64) colorCurve {
	return func(x float64) (color [3]float64) {
		for i := range color {
			color[i] = min(max(evaluate(&coefficients[i], x), 0), 1)
		}
		return color
	}
}

// evaluate calculates a polynomial. The sequence of the operations is the same as in FFmpeg.
//
// Parameters:
//   - coefficients: the factors. The last one is for the power 0.
//   - x: the variable.
func evaluate(coefficients *[8]float64, x float64) float64 {
	sum := coefficients[7] + float64(x*coefficients[6])
	for i := 2; i < len(coefficients); i++ {
		if factor := coefficients[7-i]; factor != 0 && x != 0 {
			power := libm.Pow(math.Abs(x), float64(i))
			if i&1 != 0 {
				power = math.Copysign(power, x)
			}
			sum += float64(power * factor)
		}
	}
	return sum
}

// fill calculates the tables of the planes.
//
// Parameters:
//   - tables: the table of each plane. All tables have one element for each value.
//   - isRGB: the planes have green, blue and red, and not Y, U and V.
func (p *colorPreset) fill(tables [][]int32, isRGB bool) {
	limit := float64(len(tables[0]) - 1)
	segment := 0
	for i := range tables[0] {
		v := [4]float64{3: limit}
		if p.curve != nil {
			color := p.curve(float64(i) / limit * 256)
			switch {
			case p.isYUV && isRGB:
				v[0], v[1], v[2] = greenBlueRed(color[1], color[2]-0.5, color[0]-0.5, limit)
			case p.isYUV:
				v[0], v[1], v[2] = color[1]*limit, color[2]*limit, color[0]*limit
			default:
				v[0], v[1], v[2] = planeColor(color, limit, isRGB)
			}
		} else {
			for float64(i) >= math.Ceil(p.ranges[segment].end*(limit+1)) {
				segment++
			}
			if color := p.ranges[segment].color; color != nil {
				v[0], v[1], v[2] = planeColor([3]float64{float64(color[0]), float64(color[1]), float64(color[2])}, limit, isRGB)
			} else {
				v[0], v[1], v[2] = -1, -1, -1
			}
		}
		for plane := range tables {
			tables[plane][i] = int32(float32(v[plane]))
		}
	}
}

// planeColor returns the values of the three planes for a color.
//
// Parameters:
//   - color: red, green and blue from 0 to 1.
//   - limit: the largest value.
//   - isRGB: refer to [colorPreset.fill].
func planeColor(color [3]float64, limit float64, isRGB bool) (first, second, third float64) {
	r, g, b := color[0]*limit, color[1]*limit, color[2]*limit
	if isRGB {
		return g, b, r
	}
	// The parts must have the same rounding as in FFmpeg.
	part := func(v, size float64) float64 { return v * size / 255 }
	y := float64(part(0.2126, 219)*r) + float64(part(0.7152, 219)*g) + float64(part(0.0722, 219)*b)
	u := -float64(part(0.11457, 224)*r) - float64(part(0.38543, 224)*g) + float64(part(0.5, 224)*b) + float64(limit*0.5)
	v := float64(part(0.5, 224)*r) - float64(part(0.45415, 224)*g) - float64(part(0.04585, 224)*b) + float64(limit*0.5)
	return y, u, v
}

// greenBlueRed converts a color with the coefficients of BT.709.
//
// Parameters:
//   - y: the luma from 0 to 1.
//   - u, v: the chroma from -0.5 to 0.5.
//   - limit: the largest value of the results.
func greenBlueRed(y, u, v, limit float64) (green, blue, red float64) {
	const uLimit, vLimit = 0.436, 0.615
	redPart, bluePart := 0.2126, 0.0722
	greenPart := 1 - redPart - bluePart
	clip := func(x float64) float64 { return min(max(float64(x*limit), 0), limit) }
	red = clip(y + float64(v*(1-redPart)/vLimit))
	green = clip(y - float64(u*bluePart*(1-bluePart)/(uLimit*greenPart)) - float64(v*redPart*(1-redPart)/(vLimit*greenPart)))
	blue = clip(y + float64(u*(1-bluePart)/uLimit))
	return green, blue, red
}

// colorCurves are the curves of the presets that use polynomials.
var colorCurves = map[string]colorCurve{
	"magma": polynomial([3][8]float64{
		{-7.5631093e-16, 7.4289183e-13, -2.8525484e-10, 5.4446085e-8, -5.5596238e-6, 3.0569325e-4, -2.3137421e-3, 1.2152095e-2},
		{1.3217636e-15, -1.2214648e-12, 4.4319712e-10, -8.0197993e-8, 7.6598370e-6, -3.6523704e-4, 8.4836670e-3, -2.5536888e-2},
		{-1.1446568e-15, 1.0013446e-12, -3.5651575e-10, 6.6775016e-8, -6.7120346e-6, 2.7346619e-4, 4.7969657e-3, 1.1971441e-2},
	}),
	"inferno": polynomial([3][8]float64{
		{-3.9848859e-18, 9.4821649e-14, -6.7371977e-11, 1.8469937e-8, -2.5359307e-6, 1.7959053e-4, 3.9782564e-4, 2.8845935e-4},
		{6.8408539e-16, -6.5499979e-13, 2.4562526e-10, -4.5989298e-8, 4.5723324e-6, -2.2111913e-4, 5.2023164e-3, -1.1226064e-2},
		{-2.9921470e-15, 2.5864165e-12, -8.7403799e-10, 1.4713388e-7, -1.2701505e-5, 4.5159935e-4, 3.1087989e-3, 1.9122831e-2},
	}),
	"plasma": polynomial([3][8]float64{
		{3.6196089e-16, -3.3623041e-13, 1.2324010e-10, -2.2769060e-8, 2.2297792e-6, -1.2567829e-4, 9.9791629e-3, 5.7247918e-2},
		{5.0262888e-16, -5.3193896e-13, 2.2451715e-10, -4.7529623e-8, 5.1374873e-6, -2.3260136e-4, 3.1502825e-3, 1.5362491e-2},
		{-1.7782261e-16, 2.2487839e-13, -1.0610236e-10, 2.4112644e-8, -2.6331623e-6, 8.9499751e-5, 2.1386328e-3, 5.3824268e-1},
	}),
	"viridis": polynomial([3][8]float64{
		{9.4850045e-16, -8.6629383e-13, 3.0310944e-10, -5.1340396e-8, 4.6024275e-6, -2.2744239e-4, 4.5559993e-3, 2.5662350e-1},
		{9.6461041e-17, -6.9209477e-14, 1.7625397e-11, -2.0229773e-9, 1.4900110e-7, -1.9315187e-5, 5.8967339e-3, 3.9544827e-3},
		{5.1785449e-16, -3.6663004e-13, 1.0249990e-10, -1.5431998e-8, 1.5007941e-6, -1.2001502e-4, 7.6951526e-3, 3.2292815e-1},
	}),
	"turbo": polynomial([3][8]float64{
		{-4.3683890e-15, 3.7020347e-12, -1.1712592e-9, 1.6401790e-7, -8.6842919e-6, -1.8542465e-6, 8.4485325e-3, 1.6267077e-1},
		{-4.0011069e-16, 2.7861423e-13, -6.3388921e-11, 5.8872238e-9, -5.4466522e-7, 1.8037114e-5, 1.0599869e-2, 7.6914696e-2},
		{-2.8242609e-15, 2.9234108e-12, -1.1726546e-9, 2.2552115e-7, -2.0059387e-5, 5.0595552e-4, 1.7714932e-2, 2.7271836e-1},
	}),
	"cividis": polynomial([3][8]float64{
		{-9.5484131e-16, 9.6988184e-13, -4.0058766e-10, 8.5743924e-8, -9.9644797e-6, 5.9197908e-4, -1.0361579e-2, 3.3164429e-2},
		{1.2731941e-17, -9.4238449e-15, 2.2808841e-12, -1.1548296e-10, -2.3888913e-8, 3.8986680e-6, 2.5879330e-3, 1.2769733e-1},
		{4.6004608e-16, -5.0686849e-13, 2.2753449e-10, -5.3074099e-8, 6.7196096e-6, -4.4120020e-4, 1.3435551e-2, 2.8293355e-1},
	}),
	"spectral": polynomial([3][8]float64{
		{-1.6820e-15, 1.4982e-12, -5.0442e-10, 8.0490e-8, -6.1903e-6, 1.5821e-4, 6.4359e-3, 6.2887e-1},
		{1.2526e-15, -1.2203e-12, 4.7013e-10, -8.9360e-8, 8.3839e-6, -3.6642e-4, 1.4784e-2, -9.8075e-3},
		{1.4755e-15, -1.6765e-12, 7.3188e-10, -1.5522e-7, 1.6406e-5, -7.7883e-4, 1.4502e-2, 2.1597e-1},
	}),
}
