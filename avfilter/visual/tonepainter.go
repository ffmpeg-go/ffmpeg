// pictures of the filter showcqt
// Copyright (c) 2014-2015 Muhammad Faiz <mfcc64@gmail.com>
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

// Ported to Go from libavfilter/avf_showcqt.c in FFmpeg 9.1.

package visual

import (
	"errors"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter/draw"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/stillimage"
	"github.com/avsuite-go/ffmpeg/swscale"
)

// tonePlane describes one plane of the picture. The rows of RGB have three values for each column.
type tonePlane struct {
	width            int // The number of values in a row.
	values           int // The number of values for one column.
	divideX, divideY int // The number of columns and rows for one value.
	black            byte
	colors           []float32 // The present color for each value, without the value for black.
	offsets          []float32 // The value for black, for each value.
	sums             []float32 // The colors with the value for black.
	history          []byte    // A ring of rows. In a plane with fewer rows, the ring still has all rows.
	factors          []float32 // The strength of the color for each value of a row.
	// These tables have the names of the tones: the factor for the color, and the value to add. They are empty if the picture
	// does not show the names.
	axisFactors, axisValues []float32
}

// tonePainter draws the pictures of the filter showcqt.
type tonePainter struct {
	planes   []tonePlane
	bar      int
	axis     int
	limit    float32 // A bar has its full color below this part of its height.
	heights  []float32
	inverses []float32
	factors  []float32 // The strength of the color for each column of a row.
	rows     int       // The number of rows in the history.
	position int       // The newest row.
}

// newTonePainter makes the painter.
//
// Parameters:
//   - p: the filter.
//   - format: the pixel format of the output.
func newTonePainter(p *tonePlot, format avutil.PixelFormat) tonePainter {
	t := tonePainter{
		bar: p.bar, axis: p.axis, limit: p.transparency, rows: p.history,
		heights: make([]float32, len(p.frequencies)), inverses: make([]float32, p.width), factors: make([]float32, p.width),
	}
	switch format {
	case avutil.PixelFormatRGB24:
		t.planes = []tonePlane{{values: 3, divideX: 1, divideY: 1}}
	default:
		chroma := tonePlane{values: 1, divideX: 1, divideY: 1, black: 128}
		if format != avutil.PixelFormatYUV444P {
			chroma.divideX = 2
		}
		if format == avutil.PixelFormatYUV420P {
			chroma.divideY = 2
		}
		t.planes = []tonePlane{{values: 1, divideX: 1, divideY: 1, black: 16}, chroma, chroma}
	}
	for i := range t.planes {
		plane := &t.planes[i]
		plane.width = p.width / plane.divideX * plane.values
		plane.colors, plane.offsets, plane.sums = make([]float32, plane.width), make([]float32, plane.width), make([]float32, plane.width)
		plane.factors, plane.history = make([]float32, plane.width), make([]byte, plane.width*p.history)
		for x := range plane.offsets {
			plane.offsets[x] = float32(plane.black)
		}
		for x := range plane.history {
			plane.history[x] = plane.black
		}
	}
	return t
}

// changeGamma changes the gamma of a value.
//
// Parameters:
//   - v: the value.
//   - gamma: the gamma.
func changeGamma(v, gamma float32) float32 {
	switch gamma {
	case 1:
		return v
	case 2:
		return squareRoot(v)
	case 3:
		return libm.Cbrt32(v)
	case 4:
		return squareRoot(squareRoot(v))
	}
	return libm.Exp32(libm.Log32(v) / gamma)
}

// setBars calculates the heights of the bars.
//
// Parameters:
//   - p: the filter with the powers for each frequency.
func (t *tonePainter) setBars(p *tonePlot) {
	for i, power := range p.powers {
		t.heights[i] = float32(float32(p.barVolumes[i]*.5) * (power[0] + power[1]))
	}
	for x := range t.inverses {
		height := t.heights[x]
		if n := p.perColumn; n > 1 {
			height = 0
			for _, v := range t.heights[n*x:][:n] {
				height += v
			}
			height *= 1 / float32(n)
		}
		t.heights[x] = changeGamma(height, p.barGamma)
		t.inverses[x] = 1 / (t.heights[x] + .0001)
	}
}

// setColors calculates the color of each column from the powers.
//
// Parameters:
//   - p: the filter with the powers for each frequency.
func (t *tonePainter) setColors(p *tonePlot) {
	n := p.perColumn
	for x := range t.inverses {
		var left, right float32
		for i := n * x; i < n*x+n; i++ {
			left += float32(p.powers[i][0] * p.historyVolumes[i])
			right += float32(p.powers[i][1] * p.historyVolumes[i])
		}
		if n > 1 {
			left, right = float32(1/float32(n)*left), float32(1/float32(n)*right)
		}
		var color [3]float32
		for i := range color {
			sum := float32(p.scheme[i]*left) + float32(p.scheme[i+3]*right)
			color[i] = changeGamma(min(1, sum), p.historyGamma)
		}
		if len(t.planes) == 1 {
			for i, v := range color {
				t.planes[0].colors[3*x+i] = float32(255 * v)
			}
			continue
		}
		for i, row := range p.matrix {
			if plane := &t.planes[i]; x%plane.divideX == 0 {
				plane.colors[x/plane.divideX] = float32(row[0]*color[0]) + float32(row[1]*color[1]) + float32(row[2]*color[2])
			}
		}
	}
	for i := range t.planes {
		plane := &t.planes[i]
		for x, v := range plane.colors {
			plane.sums[x] = v + plane.offsets[x]
		}
	}
}

// nearest returns the lowest 8 bits of the nearest integer.
//
// Parameters:
//   - v: a number from -2^22 to 2^22.
func nearest(v float32) byte {
	// The sum is so large that its lowest bit is 1. Thus the addition rounds the number.
	return byte(math.Float32bits(v + 3<<22))
}

// mixRow is the function that calculates a row of a picture.
var mixRow = kernel.New(mixRowPlain)

// mixRowPlain multiplies colors with factors, adds offsets and rounds the results.
//
// Parameters:
//   - dst: the row.
//   - colors, factors, offsets: the values. They have the same length as dst.
func mixRowPlain(dst []byte, colors, factors, offsets []float32) {
	colors, factors, offsets = colors[:len(dst)], factors[:len(dst)], offsets[:len(dst)]
	for x := range dst {
		dst[x] = nearest(float32(colors[x]*factors[x]) + offsets[x])
	}
}

// barRow is the function that calculates the strength of the colors for one row of the bars.
var barRow = kernel.New(barRowPlain)

// barRowPlain calculates the strength of the colors. It increases from the top of a bar to its bottom.
//
// Parameters:
//   - dst: the strength for each column. It is 0 above the bar.
//   - heights: the heights of the bars.
//   - inverses: the inverse values of the heights.
//   - low: the height of the row.
//   - limit: the bar has its full color below this part of its height.
func barRowPlain(dst, heights, inverses []float32, low, limit float32) {
	heights, inverses = heights[:len(dst)], inverses[:len(dst)]
	scale := 1 / limit
	for x := range dst {
		dst[x] = 0
		if height := heights[x]; height > low {
			factor := float32((height - low) * inverses[x])
			if factor < limit {
				dst[x] = float32(factor * scale)
			} else {
				dst[x] = 1
			}
		}
	}
}

// addHistory adds a row to the history.
func (t *tonePainter) addHistory() {
	t.position = (t.position + t.rows - 1) % t.rows
	for i := range t.planes {
		plane := &t.planes[i]
		line := plane.history[t.position*plane.width:][:plane.width]
		for x, v := range plane.sums {
			line[x] = nearest(v)
		}
	}
}

// paint draws the picture.
//
// Parameters:
//   - picture: the picture.
func (t *tonePainter) paint(picture *avutil.Frame) {
	for y := range t.bar {
		low := float32(float32(t.bar-y) * (1 / float32(t.bar)))
		barRow.Best(t.factors, t.heights, t.inverses, low, t.limit)
		for i := range t.planes {
			plane := &t.planes[i]
			if y%plane.divideY == 0 {
				mixRow.Best(plane.row(picture, i, y), plane.colors, plane.expand(t.factors), plane.offsets)
			}
		}
	}
	for i := range t.planes {
		plane := &t.planes[i]
		for y := 0; y < t.axis; y += plane.divideY {
			start, line := y/plane.divideY*plane.width, plane.row(picture, i, t.bar+y)
			mixRow.Best(line, plane.sums, plane.axisFactors[start:], plane.axisValues[start:])
		}
		for y := 0; y < t.rows; y += plane.divideY {
			start := (t.position + y) % t.rows * plane.width
			copy(plane.row(picture, i, t.bar+t.axis+y), plane.history[start:])
		}
	}
}

// row returns the values of a row.
//
// Parameters:
//   - picture: the picture.
//   - i: the index of the plane.
//   - y: the row in the picture.
func (p *tonePlane) row(picture *avutil.Frame, i, y int) []byte {
	return picture.Data[i][y/p.divideY*picture.Linesize[i]:][:p.width]
}

// expand returns the factor for each value of a row.
//
// Parameters:
//   - factors: the factor for each column.
func (p *tonePlane) expand(factors []float32) []float32 {
	if p.width == len(factors) {
		return factors
	}
	if p.values == 1 {
		for x := range p.factors {
			p.factors[x] = factors[x*p.divideX]
		}
		return p.factors
	}
	for x, v := range factors {
		copy(p.factors[x*p.values:], []float32{v, v, v})
	}
	return p.factors
}

// setAxis calculates the tables for the names of the tones.
//
// Parameters:
//   - axis: the picture with the names, with the format RGBA or YUVA444P. If it is nil, there are no names.
//   - i: the index of the plane.
//   - height: the height of the axis.
func (p *tonePlane) setAxis(axis *avutil.Frame, i, height int) {
	count, rows := p.divideX*p.divideY, height/p.divideY
	p.axisFactors, p.axisValues = make([]float32, p.width*rows), make([]float32, p.width*rows)
	for j := range p.axisValues {
		p.axisFactors[j] = 1
		if axis == nil {
			continue
		}
		x, y := j%p.width/p.values*p.divideX, j/p.width*p.divideY
		// A chroma value uses the average of the pixels in its block.
		sum, rest, total := float32(0), float32(1), 0
		for k := range count {
			value, alpha := axisPixel(axis, i+j%p.width%p.values, x+k%p.divideX, y+k/p.divideX)
			factor := float32(1 / float32(count) / 255 * float32(alpha))
			sum += float32(factor * float32(value))
			rest -= factor
			total += int(alpha)
		}
		switch total {
		case 0:
		case 255 * count:
			value, _ := axisPixel(axis, i+j%p.width%p.values, x, y)
			p.axisFactors[j], p.axisValues[j] = 0, float32(value)
		default:
			p.axisFactors[j], p.axisValues[j] = rest, sum
		}
	}
}

// axisPixel returns one color component and the alpha of a pixel in the axis.
//
// Parameters:
//   - axis: the picture with the names of the tones.
//   - i: the color component.
//   - x, y: the position.
func axisPixel(axis *avutil.Frame, i, x, y int) (value, alpha byte) {
	if axis.PixelFormat == avutil.PixelFormatRGBA {
		pixel := row(axis, y)[4*x:][:4]
		return pixel[i], pixel[3]
	}
	return axis.Data[i][y*axis.Linesize[i]+x], axis.Data[3][y*axis.Linesize[3]+x]
}

// loadAxis reads the names of the tones from a file or draws them.
//
// Parameters:
//   - p: the filter.
func (t *tonePainter) loadAxis(p *tonePlot) error {
	axis, err := p.makeAxis()
	for i := range t.planes {
		t.planes[i].setAxis(axis, i, t.axis)
	}
	if axis != nil {
		axis.Release()
	}
	return err
}

// makeAxis returns the picture with the names of the tones, or nil if the filter does not show them.
func (p *tonePlot) makeAxis() (*avutil.Frame, error) {
	if !p.showAxis {
		return nil, nil
	}
	var source *avutil.Frame
	var err error
	if p.axisFile != "" {
		if source, err = stillimage.Load(p.axisFile); err != nil {
			p.context.Log("loading axis image failed, fallback to font rendering: %v", err)
		}
	}
	if source == nil {
		if source, err = p.drawAxis(); err != nil {
			return nil, err
		}
	}
	defer source.Release()
	format := avutil.PixelFormatYUVA444P
	if p.context.Outputs[0].PixelFormat == avutil.PixelFormatRGB24 {
		format = avutil.PixelFormatRGBA
	}
	axis := &avutil.Frame{PixelFormat: format, Width: p.width, Height: p.axis}
	if err := axis.AllocateImage(); err != nil {
		return nil, err
	}
	source.Color = avutil.Color{}
	if err := swscale.New(swscale.DefaultOptions()).Scale(axis, source); err != nil {
		axis.Release()
		return nil, err
	}
	return axis, nil
}

// colorFunctions has the functions for the expression of the font color.
var colorFunctions = []eval.Function{
	{Name: "midi", Parameters: 1, Call: func(_ any, hertz, _ float64) float64 {
		return float64(libm.Log2(hertz/440)*12) + 69
	}},
	colorFunction("r", 16), colorFunction("g", 8), colorFunction("b", 0),
}

// colorFunction returns a function that converts a value to a color component.
//
// Parameters:
//   - name: the name of the function.
//   - shift: the position of the component in the color.
func colorFunction(name string, shift int) eval.Function {
	return eval.Function{Name: name, Parameters: 1, Call: func(_ any, v, _ float64) float64 {
		if !(v > 0) {
			v = 0
		}
		return float64(int(math.RoundToEven(min(v, 1)*255)) << shift)
	}}
}

// drawAxis draws the names of the tones for ten octaves with the default range of frequencies.
func (p *tonePlot) drawAxis() (*avutil.Frame, error) {
	if p.lowest != lowestTone || p.highest != highestTone {
		return nil, errors.New("only the default range of frequencies has names for the tones, use the option axisfile")
	}
	expression, err := eval.Parse(p.color, toneNames, colorFunctions...)
	if err != nil {
		return nil, err
	}
	const names = "EF G A BC D "
	const width, height = usualWidth / 2, 16
	axis := &avutil.Frame{PixelFormat: avutil.PixelFormatRGBA, Width: width, Height: height}
	if err := axis.AllocateImage(); err != nil {
		return nil, err
	}
	frequencies := toneFrequencies(p.lowest, p.highest, usualWidth)
	for x := range width {
		color := int(expression.Eval(p.toneValues(frequencies[2*x])))
		for y := range height {
			alpha := -(draw.VGA.Row(names[x/8%len(names)], y) >> (7 - x%8) & 1)
			copy(row(axis, y)[4*x:], []byte{byte(color >> 16), byte(color >> 8), byte(color), alpha})
		}
	}
	return axis, nil
}
