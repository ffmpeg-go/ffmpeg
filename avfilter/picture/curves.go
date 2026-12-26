// filter that changes the colors with curves
// Copyright (c) 2013 Clément Bœsch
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

// Ported to Go from libavfilter/vf_curves.c in FFmpeg 9.1.

package picture

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"

	"github.com/ffmpeg-go/ffmpeg/avfilter"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/avutil/eval"
)

// curveNames are the options for the points of each curve. The last curve operates on the result of the other curves.
var curveNames = [4]string{"red", "green", "blue", "master"}

// curvePresets has the points of the curves in curveNames for each value of the option preset.
var curvePresets = []struct {
	name   string
	points [4]string
}{
	{name: "none"},
	{"color_negative", [4]string{"0.129/1 0.466/0.498 0.725/0", "0.109/1 0.301/0.498 0.517/0", "0.098/1 0.235/0.498 0.423/0"}},
	{"cross_process", [4]string{
		"0/0 0.25/0.156 0.501/0.501 0.686/0.745 1/1", "0/0 0.25/0.188 0.38/0.501 0.745/0.815 1/0.815", "0/0 0.231/0.094 0.709/0.874 1/1",
	}},
	{"darker", [4]string{3: "0/0 0.5/0.4 1/1"}},
	{"increase_contrast", [4]string{3: "0/0 0.149/0.066 0.831/0.905 0.905/0.98 1/1"}},
	{"lighter", [4]string{3: "0/0 0.4/0.5 1/1"}},
	{"linear_contrast", [4]string{3: "0/0 0.305/0.286 0.694/0.713 1/1"}},
	{"medium_contrast", [4]string{3: "0/0 0.286/0.219 0.639/0.643 1/1"}},
	{"negative", [4]string{3: "0/1 1/0"}},
	{"strong_contrast", [4]string{3: "0/0 0.301/0.196 0.592/0.6 0.686/0.737 1/1"}},
	{"vintage", [4]string{"0/0.11 0.42/0.51 1/0.95", "0/0 0.50/0.48 1/1", "0/0.22 0.49/0.44 1/0.8"}},
}

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "curves", Description: "Adjust components curves.",
		Options: []string{"preset", "master", "red", "green", "blue", "all", "psfile", "plot", "interp"},
		Aliases: map[string]string{"m": "master", "r": "red", "g": "green", "b": "blue"},
		Inputs:  avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			presets := map[string]int{}
			for i, preset := range curvePresets {
				presets[preset.name] = i
			}
			f := &curves{context: c, plot: o.String("plot", ""), interpolate: naturalCurve}
			if o.NamedInt("interp", 0, 0, 1, map[string]int{"natural": 0, "pchip": 1}) == 1 {
				f.interpolate = monotonicCurve
			}
			all, file := o.String("all", ""), o.String("psfile", "")
			for i, name := range curveNames {
				if f.points[i] = o.String(name, ""); f.points[i] == "" && i < 3 {
					f.points[i] = all
				}
			}
			preset := curvePresets[o.NamedInt("preset", 0, 0, len(curvePresets)-1, presets)]
			if file != "" {
				if err := f.readPhotoshop(file); err != nil {
					return nil, err
				}
			}
			for i, points := range preset.points {
				if f.points[i] == "" {
					f.points[i] = points
				}
			}
			return f, nil
		},
	})
}

// curves changes each color with a table. The tables come from curves through the points of the user.
type curves struct {
	context     *avfilter.Context
	points      [4]string // The points of each curve, as text.
	plot        string    // The name of the file for Gnuplot, or an empty string.
	interpolate interpolation
	tables      [4]*table
}

// point is a point on a curve. The coordinates are from 0 to 1.
type point struct{ x, y float64 }

// interpolation makes a curve through a minimum of two points.
//
// Parameters:
//   - points: the points, from the left to the right.
//   - size: the number of values on the curve.
//
// The result has the value for each position. The values can be out of the permitted range.
type interpolation func(points []point, size int) []float64

// Negotiate implements [avfilter.Negotiator].
func (f *curves) Negotiate() error {
	f.context.SetCommon(avfilter.Formats{PixelFormats: avfilter.NewList(avfilter.PixelFormatsByName(rgbFormats)...)})
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (f *curves) ConfigureInput(in *avfilter.Link) error {
	depth := in.PixelFormat.Descriptor().Component[0].Depth
	var graphs [4][]int
	var points [4][]point
	for i, text := range f.points {
		var err error
		if points[i], err = parsePoints(text, 1<<depth); err != nil {
			return err
		}
		graphs[i] = f.graph(points[i], 1<<depth)
	}
	if len(points[3]) > 0 {
		for _, graph := range graphs[:3] {
			for i, v := range graph {
				graph[i] = graphs[3][v]
			}
		}
	}
	for i, graph := range graphs[:3] {
		f.tables[i] = newTable(depth, func(v int) int { return graph[min(v, len(graph)-1)] })
	}
	if f.plot != "" {
		return os.WriteFile(f.plot, plotCurves(graphs, points), 0o666)
	}
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (f *curves) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return edit(f.context, frame, func(frame *avutil.Frame) { applyTables(frame, f.tables) })
}

// parsePoints reads the points of a curve.
//
// Parameters:
//   - text: the coordinates. One character is between two numbers.
//   - size: the number of values on the curve.
func parsePoints(text string, size int) ([]point, error) {
	var points []point
	number := func() float64 {
		v, rest := eval.ParseNumber(text)
		text = rest[min(1, len(rest)):]
		return v
	}
	for text != "" {
		p := point{x: number()}
		p.y = number()
		if !(p.x >= 0 && p.x <= 1 && p.y >= 0 && p.y <= 1) {
			return nil, fmt.Errorf("the coordinates of the point %v/%v must be from 0 to 1", p.x, p.y)
		}
		if n := len(points); n > 0 && int(points[n-1].x*float64(size-1)) >= int(p.x*float64(size-1)) {
			return nil, fmt.Errorf("the point %v/%v must be more to the right of the point before it", p.x, p.y)
		}
		points = append(points, p)
	}
	return points, nil
}

// graph calculates the value for each position on a curve.
//
// Parameters:
//   - points: the points. If there are no points, the curve does not change the values.
//   - size: the number of values.
func (f *curves) graph(points []point, size int) []int {
	graph := make([]int, size)
	var values []float64
	if len(points) > 1 {
		values = f.interpolate(points, size)
	}
	for i := range graph {
		switch len(points) {
		case 0:
			graph[i] = i
		case 1:
			graph[i] = int(points[0].y * float64(size-1))
		default:
			graph[i] = min(max(int(values[i]), 0), size-1)
		}
	}
	return graph
}

// naturalCurve makes a natural cubic spline. Refer to "Cubic Splines" by Steven Rauch and John Stockie.
//
// Parameters: refer to [interpolation].
func naturalCurve(points []point, size int) []float64 {
	n, scale := len(points), float64(size-1)
	// The second derivatives of the spline are the solution of a tridiagonal system of linear equations. The next loop
	// removes the values below the diagonal, and the loop after it finds the solution.
	widths, above, second := make([]float64, n-1), make([]float64, n), make([]float64, n)
	for i := range widths {
		widths[i] = points[i+1].x - points[i].x
	}
	for i := 1; i < n; i++ {
		below, main, right := 0.0, 1.0, 0.0
		if i < n-1 {
			below, main, above[i] = widths[i-1], 2*(widths[i-1]+widths[i]), widths[i]
			right = 6 * ((points[i+1].y-points[i].y)/widths[i] - (points[i].y-points[i-1].y)/widths[i-1])
		}
		factor := 1.0
		if d := main - float64(below*above[i-1]); d != 0 {
			factor = 1 / d
		}
		above[i] *= factor
		second[i] = (right - float64(below*second[i-1])) * factor
	}
	for i := n - 2; i >= 0; i-- {
		second[i] -= float64(above[i] * second[i+1])
	}

	values := make([]float64, size)
	for i := range int(points[0].x * scale) {
		values[i] = points[0].y * scale
	}
	for i, width := range widths {
		// These are the factors of the polynomial for one part of the curve.
		p, next := points[i], points[i+1]
		b := (next.y-p.y)/width - float64(width*second[i]/2) - float64(width*(second[i+1]-second[i])/6)
		c, d := second[i]/2, (second[i+1]-second[i])/(6*width)
		start := int(p.x * scale)
		for x := start; x <= int(next.x*scale); x++ {
			t := float64(x-start) / scale
			values[x] = (p.y + float64(b*t) + float64(float64(c*t)*t) + float64(float64(float64(d*t)*t)*t)) * scale
		}
	}
	last := points[n-1]
	for i := int(last.x * scale); i < size; i++ {
		values[i] = last.y * scale
	}
	return values
}

// monotonicCurve makes a curve that has no maximum or minimum between two points. The method is "Piecewise Cubic Hermite
// Interpolating Polynomial" by F. N. Fritsch and J. Butland.
//
// Parameters: refer to [interpolation].
func monotonicCurve(points []point, size int) []float64 {
	scaled := slices.Clone(points)
	for i := range scaled {
		scaled[i].x *= float64(size - 1)
		scaled[i].y *= float64(size - 1)
	}
	values := make([]float64, size)
	if len(points) == 2 {
		slope := (scaled[1].y - scaled[0].y) / (scaled[1].x - scaled[0].x)
		start := scaled[0].y - float64(scaled[0].x*slope)
		for i := range values {
			values[i] = float64(float64(i)*slope) + start
		}
		return values
	}
	slopes := monotonicSlopes(scaled)
	// half is the influence of one end point. The parameter t is 1 at this point and 0 at the other point.
	half := func(t, y, slope float64) float64 {
		square := float64(t * t)
		cube := float64(square * t)
		return float64(y*(float64(3*square)-float64(2*cube))) + float64(slope*(cube-square))
	}
	part, last := 0, len(scaled)-1
	for i := range values {
		x := float64(i)
		for part < last && x >= scaled[part+1].x {
			part++
		}
		switch {
		case x < scaled[0].x:
			values[i] = scaled[0].y
		case part == last:
			values[i] = scaled[last].y
		default:
			p, next := scaled[part], scaled[part+1]
			width := next.x - p.x
			t := (x - p.x) / width
			values[i] = half(1-t, p.y, -width*slopes[part]) + half(t, next.y, width*slopes[part+1])
		}
	}
	return values
}

// monotonicSlopes returns the slope of the curve at each point.
//
// Parameters:
//   - points: a minimum of three points.
func monotonicSlopes(points []point) []float64 {
	n := len(points) - 1
	widths, lines, slopes := make([]float64, n), make([]float64, n), make([]float64, n+1)
	for i := range widths {
		widths[i] = points[i+1].x - points[i].x
		lines[i] = (points[i+1].y - points[i].y) / widths[i]
	}
	for i := 1; i < n; i++ {
		if lines[i-1]*lines[i] > 0 {
			first, second := 2*widths[i]+widths[i-1], widths[i]+2*widths[i-1]
			slopes[i] = (first + second) / (first/lines[i-1] + second/lines[i])
		}
	}
	slopes[0] = edgeSlope(widths[0], widths[1], lines[0], lines[1])
	slopes[n] = edgeSlope(widths[n-1], widths[n-2], lines[n-1], lines[n-2])
	return slopes
}

// edgeSlope returns the slope at the first or the last point.
//
// Parameters:
//   - width, nextWidth: the distances between the points nearest to the edge.
//   - line, nextLine: the slopes of the lines between these points.
func edgeSlope(width, nextWidth, line, nextLine float64) float64 {
	sign := func(v float64) int {
		switch {
		case v > 0:
			return 1
		case v < 0:
			return -1
		}
		return 0
	}
	slope := (float64((2*width+nextWidth)*line) - float64(width*nextLine)) / (width + nextWidth)
	switch {
	case sign(slope) != sign(line):
		return 0
	case sign(line) != sign(nextLine) && math.Abs(slope) > 3*math.Abs(line):
		return 3 * line
	}
	return slope
}

// readPhotoshop reads the points from a file with curves of Photoshop. It keeps the points that the user gave.
//
// Parameters:
//   - name: the name of the file.
func (f *curves) readPhotoshop(name string) error {
	data, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	short := false
	next := func() int {
		if len(data) < 2 {
			short = true
			return 0
		}
		v := binary.BigEndian.Uint16(data)
		data = data[2:]
		return int(v)
	}
	next() // The version.
	count := next()
	for _, curve := range []int{3, 0, 1, 2}[:min(count, 4)] {
		var text strings.Builder
		for range next() {
			y, x := next(), next()
			if short {
				break
			}
			fmt.Fprintf(&text, "%f/%f ", float64(x)/255, float64(y)/255)
		}
		if f.points[curve] == "" {
			f.points[curve] = text.String()
		}
	}
	if short {
		return errors.New("the file with the curves is too short")
	}
	return nil
}

// plotCurves makes a program that draws the curves with Gnuplot.
//
// Parameters:
//   - graphs: the values of the curves.
//   - points: the points of the curves.
func plotCurves(graphs [4][]int, points [4][]point) []byte {
	b := []byte("set xtics 0.1\nset ytics 0.1\nset size square\nset grid\n")
	separator := "plot "
	for i, color := range []string{"red", "green", "blue", "#404040"} {
		b = fmt.Appendf(b, "%s'-' using 1:2 with lines lc '%s' title ''", separator, color)
		if len(points[i]) > 0 {
			b = fmt.Appendf(b, ", '-' using 1:2 with points pointtype 3 lc '%s' title ''", color)
		}
		separator = ", "
	}
	b = append(b, '\n')
	for i, graph := range graphs {
		scale := 1 / float64(len(graph)-1)
		for x, y := range graph {
			b = fmt.Appendf(b, "%f %f\n", float64(x)*scale, float64(y)*scale)
		}
		b = append(b, "e\n"...)
		if len(points[i]) > 0 {
			for _, p := range points[i] {
				b = fmt.Appendf(b, "%f %f\n", p.x, p.y)
			}
			b = append(b, "e\n"...)
		}
	}
	return b
}
