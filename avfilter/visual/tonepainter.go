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

	"github.com/ffmpeg-go/ffmpeg/avfilter/draw"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/avutil/eval"
	"github.com/ffmpeg-go/ffmpeg/internal/libm"
	"github.com/ffmpeg-go/ffmpeg/internal/stillimage"
	"github.com/ffmpeg-go/ffmpeg/swscale"
)

// toneComponent describes how one color component is in the memory.
type toneComponent struct {
	plane, first, step int
	divideX, divideY   int     // The number of columns and rows for one value.
	black              float32 // The value for black.
}

// tonePainter draws the pictures of the filter showcqt.
type tonePainter struct {
	components [3]toneComponent
	bar        int
	limit      float32 // A bar has its full color below this part of its height.
	colors     [][3]float32
	heights    []float32
	inverses   []float32
	factors    []float32     // The strength of the color for each column of a row.
	axis       *avutil.Frame // The names of the tones. It is nil if the picture does not show them.
	axisHeight int

	history  [][]byte // A ring of rows for each plane. In a plane with fewer rows, the ring still has all rows.
	widths   []int    // The number of bytes in a row of each plane.
	rows     int
	position int // The newest row.
}

// newTonePainter makes the painter.
//
// Parameters:
//   - p: the filter.
//   - format: the pixel format of the output.
func newTonePainter(p *tonePlot, format avutil.PixelFormat) tonePainter {
	t := tonePainter{
		bar: p.bar, limit: p.transparency, colors: make([][3]float32, p.width), heights: make([]float32, len(p.frequencies)),
		inverses: make([]float32, p.width), factors: make([]float32, p.width), axisHeight: p.axis, rows: p.history,
	}
	if format == avutil.PixelFormatRGB24 {
		for i := range t.components {
			t.components[i] = toneComponent{first: i, step: 3, divideX: 1, divideY: 1}
		}
		t.widths = []int{3 * p.width}
	} else {
		t.widths = []int{p.width, p.width, p.width}
		for i := range t.components {
			c := toneComponent{plane: i, step: 1, divideX: 1, divideY: 1, black: 128}
			if i == 0 {
				c.black = 16
			} else {
				if format != avutil.PixelFormatYUV444P {
					c.divideX = 2
				}
				if format == avutil.PixelFormatYUV420P {
					c.divideY = 2
				}
			}
			t.widths[i] /= c.divideX
			t.components[i] = c
		}
	}
	t.history = make([][]byte, len(t.widths))
	for i, width := range t.widths {
		t.history[i] = make([]byte, width*p.history)
		for j := range t.history[i] {
			t.history[i][j] = byte(t.components[i].black)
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
	for x := range t.colors {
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
	rgb := t.components[0].step == 3
	n := p.perColumn
	for x := range t.colors {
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
		if rgb {
			for i := range color {
				t.colors[x][i] = float32(255 * color[i])
			}
			continue
		}
		for i, row := range p.matrix {
			t.colors[x][i] = float32(row[0]*color[0]) + float32(row[1]*color[1]) + float32(row[2]*color[2])
		}
	}
}

// nearest returns the nearest integer. It uses the lowest 8 bits.
//
// Parameters:
//   - v: the number.
func nearest(v float32) byte { return byte(int32(math.RoundToEven(float64(v)))) }

// addHistory adds a row to the history.
func (t *tonePainter) addHistory() {
	t.position = (t.position + t.rows - 1) % t.rows
	for i, c := range t.components {
		line := t.history[c.plane][t.position*t.widths[c.plane]:][:t.widths[c.plane]]
		for x, position := 0, c.first; x < len(t.colors); x, position = x+c.divideX, position+c.step {
			line[position] = nearest(t.colors[x][i] + c.black)
		}
	}
}

// paint draws the picture.
//
// Parameters:
//   - picture: the picture.
func (t *tonePainter) paint(picture *avutil.Frame) {
	for y := range t.bar {
		t.paintBars(picture, y)
	}
	for y := range t.axisHeight {
		t.paintAxis(picture, y)
	}
	top := t.bar + t.axisHeight
	for p, history := range t.history {
		divide := t.components[p].divideY
		for y := 0; y < t.rows; y += divide {
			start := (t.position + y) % t.rows * t.widths[p]
			copy(picture.Data[p][(top+y)/divide*picture.Linesize[p]:], history[start:][:t.widths[p]])
		}
	}
}

// paintBars draws one row of the bars.
//
// Parameters:
//   - picture: the picture.
//   - y: the row.
func (t *tonePainter) paintBars(picture *avutil.Frame, y int) {
	low := float32(float32(t.bar-y) * (1 / float32(t.bar)))
	for x := range t.factors {
		t.factors[x] = 0
		if height := t.heights[x]; height > low {
			factor := float32((height - low) * t.inverses[x])
			if factor < t.limit {
				t.factors[x] = float32(factor * (1 / t.limit))
			} else {
				t.factors[x] = 1
			}
		}
	}
	for i, c := range t.components {
		if y%c.divideY != 0 {
			continue
		}
		line := picture.Data[c.plane][y/c.divideY*picture.Linesize[c.plane]:]
		for x, position := 0, c.first; x < len(t.colors); x, position = x+c.divideX, position+c.step {
			line[position] = nearest(float32(t.factors[x]*t.colors[x][i]) + c.black)
		}
	}
}

// paintAxis draws one row of the names of the tones above the present colors.
//
// Parameters:
//   - picture: the picture.
//   - y: the row in the axis.
func (t *tonePainter) paintAxis(picture *avutil.Frame, y int) {
	for i, c := range t.components {
		if y%c.divideY != 0 {
			continue
		}
		line := picture.Data[c.plane][(t.bar+y)/c.divideY*picture.Linesize[c.plane]:]
		count := c.divideX * c.divideY
		for x, position := 0, c.first; x < len(t.colors); x, position = x+c.divideX, position+c.step {
			color := t.colors[x][i] + c.black
			if t.axis == nil {
				line[position] = nearest(color)
				continue
			}
			// The value is the average of the pixels for one chroma value.
			sum, rest, total := float32(0), float32(1), 0
			for j := range count {
				value, alpha := t.axisPixel(i, x+j%c.divideX, y+j/c.divideX)
				factor := float32(1 / float32(count) / 255 * float32(alpha))
				sum += float32(factor * float32(value))
				rest -= factor
				total += int(alpha)
			}
			switch total {
			case 0:
				line[position] = nearest(color)
			case 255 * count:
				line[position], _ = t.axisPixel(i, x, y)
			default:
				line[position] = nearest(sum + float32(rest*color))
			}
		}
	}
}

// axisPixel returns one color component and the alpha of a pixel in the axis.
//
// Parameters:
//   - i: the color component.
//   - x, y: the position.
func (t *tonePainter) axisPixel(i, x, y int) (value, alpha byte) {
	if t.axis.PixelFormat == avutil.PixelFormatRGBA {
		pixel := t.axis.Data[0][y*t.axis.Linesize[0]+4*x:][:4]
		return pixel[i], pixel[3]
	}
	return t.axis.Data[i][y*t.axis.Linesize[i]+x], t.axis.Data[3][y*t.axis.Linesize[3]+x]
}

// loadAxis reads the axis from a file or draws it.
//
// Parameters:
//   - p: the filter.
func (t *tonePainter) loadAxis(p *tonePlot) error {
	if !p.showAxis {
		return nil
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
			return err
		}
	}
	defer source.Release()
	format := avutil.PixelFormatYUVA444P
	if t.components[0].step == 3 {
		format = avutil.PixelFormatRGBA
	}
	axis := &avutil.Frame{PixelFormat: format, Width: p.width, Height: p.axis}
	if err := axis.AllocateImage(); err != nil {
		return err
	}
	source.Color = avutil.Color{}
	if err := swscale.New(swscale.DefaultOptions()).Scale(axis, source); err != nil {
		return err
	}
	t.axis = axis
	return nil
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

// close releases the memory.
func (t *tonePainter) close() {
	if t.axis != nil {
		t.axis.Release()
	}
}
