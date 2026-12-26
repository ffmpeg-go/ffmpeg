// convolution and edge filters
// Copyright (c) 2012-2013 Oka Motofumi (chikuzen.mo at gmail dot com)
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

// Ported to Go from libavfilter/vf_convolution.c and libavfilter/convolution.h in FFmpeg 9.1.

package picture

import (
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	var options []string
	for _, name := range []string{"m", "rdiv", "bias", "mode"} {
		for plane := range 4 {
			options = append(options, fmt.Sprint(plane, name))
		}
	}
	avfilter.Register(&avfilter.Descriptor{
		Name: "convolution", Description: "Apply convolution filter.", Options: options,
		Commands: avfilter.AllOptions,
		Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			f := &convolution{FormatFilter: pixels.NewFormatFilter(c, blurFormats)}
			var err error
			for plane := range f.planes {
				f.planes[plane], err = parseWeights(o, plane)
				if err != nil {
					return nil, err
				}
			}
			return f, nil
		},
	})
	registerEdges("prewitt", "Apply prewitt operator.", func() edgeDetector { return gradientOf(1, 1, 1) })
	registerEdges("sobel", "Apply sobel operator.", func() edgeDetector { return gradientOf(1, 2, 1) })
	registerEdges("scharr", "Apply scharr operator.", func() edgeDetector { return gradientOf(47, 162, 256) })
	registerEdges("roberts", "Apply roberts cross operator.", func() edgeDetector {
		g := &gradient{unit: 1}
		g.first.add(-1, -1, 1)
		g.first.add(0, -1, -1)
		g.second.add(0, 0, 1)
		g.second.add(-1, 0, -1)
		return g
	})
	registerEdges("kirsch", "Apply kirsch operator.", func() edgeDetector { return kirsch{} })
}

// tap is the position of a value relative to the result.
type tap struct{ x, y int }

// taps are the values and the weights of a convolution.
type taps struct {
	taps    []tap
	weights []int32
	values  [][]uint16 // The values of the taps for the current row.
}

// add adds a value to the convolution.
//
// Parameters:
//   - x, y: the position relative to the result.
//   - weight: the weight.
func (t *taps) add(x, y int, weight int32) {
	t.taps, t.weights = append(t.taps, tap{x, y}), append(t.weights, weight)
	t.values = append(t.values, nil)
}

// sum calculates the sums for a row.
//
// Parameters:
//   - sums: receives the sums.
//   - rows: the rows of the picture.
//   - area: describes the rows.
func (t *taps) sum(sums []int32, rows [][]uint16, area neighborhood) {
	for i, at := range t.taps {
		t.values[i] = rows[at.y+area.down][at.x+area.across:][:len(sums)]
	}
	sumProducts.Best(sums, t.values, t.weights)
}

// weights is the convolution for one plane.
type weights struct {
	taps
	across, down int // The distance to the edges of the matrix.
	scale, bias  float32
}

// matrixShape tells where the elements of a matrix are.
type matrixShape int

// These are the shapes of a matrix.
const (
	matrixSquare matrixShape = iota
	matrixRow
	matrixColumn
)

// largestMatrix is the largest number of elements.
const largestMatrix = 49

// parseWeights reads the options for one plane.
//
// Parameters:
//   - o: the options.
//   - plane: the index of the plane.
func parseWeights(o *avutil.Options, plane int) (*weights, error) {
	name := func(s string) string { return fmt.Sprint(plane, s) }
	fields := strings.FieldsFunc(o.String(name("m"), "0 0 0 0 1 0 0 0 0"), func(r rune) bool { return r == ' ' || r == '|' })
	fields = fields[:min(len(fields), largestMatrix)]
	w := &weights{
		scale: float32(o.Float(name("rdiv"), 0, 0, math.MaxInt32)), bias: float32(o.Float(name("bias"), 0, 0, math.MaxInt32)),
	}
	shape := avutil.Choice(o, name("mode"), matrixSquare, map[string]matrixShape{
		"square": matrixSquare, "row": matrixRow, "column": matrixColumn,
	})
	if len(fields)%2 == 0 {
		return nil, errors.New("number of matrix elements must be odd")
	}
	columns := len(fields)
	switch shape {
	case matrixRow:
		w.across = columns / 2
	case matrixColumn:
		w.down, columns = columns/2, 1
	default:
		columns = int(math.Sqrt(float64(len(fields))))
		if columns*columns != len(fields) || columns == 1 {
			return nil, fmt.Errorf("a square matrix cannot have %d elements", len(fields))
		}
		w.across, w.down = columns/2, columns/2
	}
	sum := float32(0)
	for i, text := range fields {
		weight := int32(leadingInteger(text))
		sum += float32(weight)
		if weight != 0 {
			w.add(i%columns-w.across, i/columns-w.down, weight)
		}
	}
	if sum == 0 {
		sum = 1
	}
	if w.scale == 0 {
		w.scale = 1 / sum
	}
	return w, nil
}

// convolution replaces each value with a weighted sum of the values near it.
type convolution struct {
	pixels.FormatFilter
	planes [4]*weights
	sums   []int32
}

// FilterFrame implements [avfilter.FrameFilter].
func (c *convolution) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Replace(c.Context, frame, func(out *avutil.Frame) {
		d := frame.PixelFormat.Descriptor()
		limit := float32(int(1)<<d.Component[0].Depth - 1)
		c.sums = make([]int32, max(len(c.sums), frame.Width))
		for plane, w := range c.planes[:d.Planes()] {
			area := neighborhood{across: w.across, down: w.down}
			area.each(out, frame, plane, func(dst []uint16, rows [][]uint16) {
				sums := c.sums[:len(dst)]
				w.sum(sums, rows, area)
				scaleSums.Best(dst, sums, w.scale, w.bias, limit)
			})
		}
	})
}

// These parts of the filters have versions with vectors.
var (
	sumProducts = kernel.New(sumProductsPlain)
	scaleSums   = kernel.New(scaleSumsPlain)
	magnitudes  = kernel.New(magnitudesPlain)
	compass     = kernel.New(compassPlain)
)

// sumProductsPlain adds the products of values and weights. The sums can overflow, as in FFmpeg.
//
// Parameters:
//   - sums: receives the sums.
//   - rows: the values. Each slice has the length of sums.
//   - weights: the weight for each slice.
func sumProductsPlain(sums []int32, rows [][]uint16, weights []int32) {
	clear(sums)
	for i, row := range rows {
		weight := weights[i]
		for x, v := range row[:len(sums)] {
			sums[x] += int32(v) * weight
		}
	}
}

// scaleSumsPlain converts sums to values.
//
// Parameters:
//   - dst: receives the values.
//   - sums: the sums. The slice has the length of dst.
//   - scale: the factor for the sums.
//   - bias: the function adds this number.
//   - limit: the largest value.
func scaleSumsPlain(dst []uint16, sums []int32, scale, bias, limit float32) {
	for i, sum := range sums[:len(dst)] {
		dst[i] = uint16(min(max(float32(float32(sum)*scale)+bias+0.5, 0), limit))
	}
}

// edgeDetector calculates how quickly the values change at each position.
type edgeDetector interface {
	// detect calculates one row.
	//
	// Parameters:
	//   - dst: receives the values.
	//   - rows: the rows above, at and below the position. They have one more value at the two ends.
	//   - scale, bias: the factor for the result, and the number to add.
	//   - limit: the largest value.
	detect(dst []uint16, rows [][]uint16, scale, bias, limit float32)
}

// edges is a filter that shows the edges in a picture.
type edges struct {
	planeFilter
	detector    edgeDetector
	scale, bias float32
}

// registerEdges adds a filter that shows edges.
//
// Parameters:
//   - name, description: the texts for the user.
//   - detector: makes the method.
func registerEdges(name, description string, detector func() edgeDetector) {
	avfilter.Register(&avfilter.Descriptor{
		Name: name, Description: description, Options: []string{"planes", "scale", "delta"},
		Commands: avfilter.AllOptions,
		Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &edges{
				planeFilter: newPlaneFilter(c, o), detector: detector(),
				scale: float32(o.Float("scale", 1, 0, 65535)), bias: float32(o.Float("delta", 0, -65535, 65535)),
			}, nil
		},
	})
}

// FilterFrame implements [avfilter.FrameFilter].
func (e *edges) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Replace(e.Context, frame, func(out *avutil.Frame) {
		limit := float32(int(1)<<frame.PixelFormat.Descriptor().Component[0].Depth - 1)
		e.each(frame, func(plane int) {
			neighborhood{across: 1, down: 1}.each(out, frame, plane, func(dst []uint16, rows [][]uint16) {
				e.detector.detect(dst, rows, e.scale, e.bias, limit)
			})
		})
	})
}

// gradient calculates the length of a vector that has two convolutions as its coordinates.
type gradient struct {
	first, second taps
	unit          float32 // The factor for the coordinates.
	a, b          []int32
}

// gradientOf returns the usual gradient: the difference of two rows, and the difference of two columns.
//
// Parameters:
//   - corner, side: the weights for the corners of the area and for the values between them.
//   - divisor: the function divides the sums by this number. It must be a power of two.
func gradientOf(corner, side int32, divisor float32) *gradient {
	g := &gradient{unit: 1 / divisor}
	for i, weight := range []int32{corner, side, corner} {
		g.first.add(i-1, -1, -weight)
		g.first.add(i-1, 1, weight)
		g.second.add(-1, i-1, -weight)
		g.second.add(1, i-1, weight)
	}
	return g
}

// detect implements [edgeDetector].
func (g *gradient) detect(dst []uint16, rows [][]uint16, scale, bias, limit float32) {
	if len(g.a) < len(dst) {
		g.a, g.b = make([]int32, len(dst)), make([]int32, len(dst))
	}
	area := neighborhood{across: 1, down: 1}
	a, b := g.a[:len(dst)], g.b[:len(dst)]
	g.first.sum(a, rows, area)
	g.second.sum(b, rows, area)
	magnitudes.Best(dst, a, b, g.unit, scale, bias, limit)
}

// magnitudesPlain calculates the lengths of vectors.
//
// Parameters:
//   - dst: receives the lengths.
//   - a, b: the coordinates. The slices have the length of dst.
//   - unit: the factor for the coordinates.
//   - scale, bias: the factor for the result, and the number to add.
//   - limit: the largest result.
func magnitudesPlain(dst []uint16, a, b []int32, unit, scale, bias, limit float32) {
	for i := range dst {
		x, y := float32(a[i])*unit, float32(b[i])*unit
		length := float32(math.Sqrt(float64(float32(x*x) + float32(y*y))))
		dst[i] = uint16(min(max(float32(length*scale)+bias, 0), limit))
	}
}

// kirsch compares the eight directions, and uses the one with the largest difference.
type kirsch struct{}

// detect implements [edgeDetector].
func (kirsch) detect(dst []uint16, rows [][]uint16, scale, bias, limit float32) {
	top, middle, bottom := rows[0], rows[1], rows[2]
	// A circle around the center has a different order. FFmpeg uses the order from the top left to the bottom right.
	compass.Best(dst, &[8][]uint16{
		top, top[1:], top[2:], middle, middle[2:], bottom, bottom[1:], bottom[2:],
	}, scale, bias, limit)
}

// compassPlain calculates the largest difference between three consecutive values and the five other values.
//
// Parameters:
//   - dst: receives the values.
//   - around: the eight values around each position. The first one comes after the last one.
//   - scale, bias: the factor for the result, and the number to add.
//   - limit: the largest value.
func compassPlain(dst []uint16, around *[8][]uint16, scale, bias, limit float32) {
	for x := range dst {
		var ring [8]int32
		total := int32(0)
		for i, values := range around {
			ring[i] = int32(values[x])
			total += ring[i]
		}
		largest := int32(0)
		for i, v := range ring {
			largest = max(largest, v+ring[(i+1)%8]+ring[(i+2)%8])
		}
		// The three values have the weight 5, and the others have the weight -3.
		dst[x] = uint16(min(max(float32(float32(8*largest-3*total)*scale)+bias, 0), limit))
	}
}
