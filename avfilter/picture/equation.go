// filter that calculates each pixel with an expression
// Copyright (c) 2006 Michael Niedermayer <michaelni@gmx.at>
// Copyright (c) 2012 Clément Bœsch <u pkh me>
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

// Ported to Go from libavfilter/vf_geq.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	options, aliases := []string{}, map[string]string{"i": "interpolation"}
	for _, v := range [][2]string{
		{"lum_expr", "lum"}, {"cb_expr", "cb"}, {"cr_expr", "cr"}, {"alpha_expr", "a"}, {"red_expr", "r"}, {"green_expr", "g"}, {"blue_expr", "b"},
	} {
		options = append(options, v[0])
		aliases[v[1]] = v[0]
	}
	avfilter.Register(&avfilter.Descriptor{
		Name: "geq", Description: "Apply generic equation to each pixel.", Options: append(options, "interpolation"), Aliases: aliases,
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: newEquation,
	})
}

// equation calculates each value of a picture with an expression.
type equation struct {
	pixels.FormatFilter
	expressions [4]*eval.Expression // One for each plane.
	smooth      bool                // A position with a fraction gives a mean value of the 4 nearest values.
	sources     [4]equationSource
}

// The variables of the expressions. The order must be the same as in equationNames.
const (
	equationX = iota
	equationY
	equationWidth
	equationHeight
	equationNumber
	equationScaleX
	equationScaleY
	equationTime
)

var equationNames = []string{"X", "Y", "W", "H", "N", "SW", "SH", "T"}

// newEquation makes the filter.
//
// Parameters:
//   - c: the filter.
//   - o: the options.
func newEquation(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	e := &equation{smooth: o.NamedInt("interpolation", 1, 0, 1, map[string]int{"nearest": 0, "n": 0, "bilinear": 1, "b": 1}) == 1}
	luma, blue, red := o.String("lum_expr", ""), o.String("cb_expr", ""), o.String("cr_expr", "")
	rgb := [3]string{o.String("green_expr", ""), o.String("blue_expr", ""), o.String("red_expr", "")}
	isRGB := rgb != [3]string{}
	if !isRGB && luma == "" {
		return nil, errors.New("an expression for the luma or for a color is necessary")
	}
	if isRGB && (luma != "" || blue != "" || red != "") {
		return nil, errors.New("only expressions for YCbCr or only expressions for RGB are permitted")
	}

	// Without an expression, a chroma plane uses the other chroma plane, or luma. A color does not change.
	texts, names := [4]string{luma, blue, red, o.String("alpha_expr", "")}, []string{"lum", "cb", "cr", "alpha"}
	e.FormatFilter = pixels.NewFormatFilter(c, pixels.YUVFormats8+pixels.YUVFormats16+pixels.YUVAlphaFormats16+pixels.GrayFormats+"grayf32")
	switch {
	case isRGB:
		names = []string{"g", "b", "r", "alpha"}
		e.Formats = planarRGB + planarFloatRGB
		for i, text := range rgb {
			if texts[i] = text; text == "" {
				texts[i] = names[i] + "(X,Y)"
			}
		}
	case blue == "" && red == "":
		texts[1], texts[2] = luma, luma
	case blue == "":
		texts[1] = red
	case red == "":
		texts[2] = blue
	}
	if texts[3] == "" {
		texts[3] = "0"
	}
	for i, text := range texts {
		functions := e.functions("p", i)
		for source, name := range names {
			functions = append(functions, e.functions(name, source)...)
		}
		var err error
		if e.expressions[i], err = eval.Parse(text, equationNames, functions...); err != nil {
			return nil, err
		}
	}
	return e, nil
}

// functions returns the functions of the expressions that read a plane.
//
// Parameters:
//   - name: the name of the plane.
//   - plane: the index of the plane.
func (e *equation) functions(name string, plane int) []eval.Function {
	source := &e.sources[plane]
	read := source.near
	if e.smooth {
		read = source.between
	}
	return []eval.Function{
		{Name: name, Parameters: 2, Call: func(_ any, x, y float64) float64 { return read(x, y) }},
		{Name: name + "sum", Parameters: 2, Call: func(_ any, x, y float64) float64 { return source.sum(x, y) }},
	}
}

// FilterFrame implements [avfilter.FrameFilter].
func (e *equation) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	d := frame.PixelFormat.Descriptor()
	for i := range e.sources {
		e.sources[i].reset(frame, i)
	}
	return pixels.Draw(e.Context, frame, func(out *avutil.Frame) {
		values := make([]float64, len(equationNames))
		values[equationNumber], values[equationTime] = float64(in.FramesOut), in.PTSSeconds(frame.PTS)
		for plane := range d.Planes() {
			width, height := pixels.PlaneSize(frame, plane)
			values[equationWidth], values[equationHeight] = float64(width), float64(height)
			values[equationScaleX], values[equationScaleY] = float64(width)/float64(in.Width), float64(height)/float64(in.Height)
			for y := range height {
				values[equationY] = float64(y)
				switch depth := d.Component[0].Depth; {
				case depth <= 8:
					evaluateRow(e.expressions[plane], values, pixels.PlaneRow[uint8](out, plane, y, width), pixels.ToInt32)
				case depth <= 16:
					evaluateRow(e.expressions[plane], values, pixels.PlaneRow[uint16](out, plane, y, width), pixels.ToInt32)
				default:
					evaluateRow(e.expressions[plane], values, pixels.PlaneRow[float32](out, plane, y, width), func(v float64) float32 { return float32(v) })
				}
			}
		}
	})
}

// evaluateRow calculates the values of a row.
//
// Parameters:
//   - e: the expression.
//   - values: the variables. The function changes the variable X.
//   - row: receives the results.
//   - convert: converts a result to a number that the type of the row can have. The row keeps only the low bits of an integer.
func evaluateRow[T pixels.Value, N int32 | float32](e *eval.Expression, values []float64, row []T, convert func(v float64) N) {
	for x := range row {
		values[equationX] = float64(x)
		row[x] = T(convert(e.Eval(values)))
	}
}

// equationSource gives the values of an input plane to the expressions. It converts the plane only if an expression uses it.
type equationSource struct {
	frame         *avutil.Frame // The input, or nil if it does not have this plane.
	plane         int
	width, height int
	values        []float32 // The values of the plane. A 32-bit number has the exact value of all supported types.
	sums          []float64 // For each position, the sum of all values above it and to the left.
	loaded, added bool      // These are true if values and sums are ready for the current frame.
}

// reset selects the next frame.
//
// Parameters:
//   - frame: the frame.
//   - plane: the index of the plane.
func (s *equationSource) reset(frame *avutil.Frame, plane int) {
	s.frame, s.plane, s.loaded, s.added = nil, plane, false, false
	if plane < frame.PixelFormat.Descriptor().Planes() {
		s.frame = frame
		s.width, s.height = pixels.PlaneSize(frame, plane)
	}
}

// load converts the values of the plane. The result is false if there is no plane.
func (s *equationSource) load() bool {
	if s.loaded || s.frame == nil {
		return s.loaded
	}
	if s.values == nil {
		s.values = make([]float32, s.width*s.height)
	}
	depth := s.frame.PixelFormat.Descriptor().Component[0].Depth
	for y := range s.height {
		dst := s.values[y*s.width:][:s.width]
		switch {
		case depth <= 8:
			bytesToFloats.Best(dst, pixels.PlaneRow[uint8](s.frame, s.plane, y, s.width))
		case depth <= 16:
			wordsToFloats.Best(dst, pixels.PlaneRow[uint16](s.frame, s.plane, y, s.width))
		default:
			copy(dst, pixels.PlaneRow[float32](s.frame, s.plane, y, s.width))
		}
	}
	s.loaded = true
	return true
}

// limitPosition returns the nearest position in the plane.
//
// Parameters:
//   - v: the position. If it is not a number, the result is 0.
//   - size: the width or the height.
func limitPosition(v float64, size int) float64 {
	if !(v > 0) {
		return 0
	}
	return min(v, float64(size-1))
}

// near returns a value of the plane. It ignores the fractions of the position.
//
// Parameters:
//   - x, y: the position.
func (s *equationSource) near(x, y float64) float64 {
	if !s.loaded && !s.load() {
		return 0
	}
	return float64(s.values[int(limitPosition(y, s.height))*s.width+int(limitPosition(x, s.width))])
}

// between returns a mean value of the 4 values around a position.
//
// Parameters:
//   - x, y: the position.
func (s *equationSource) between(x, y float64) float64 {
	if !s.loaded && !s.load() {
		return 0
	}
	x, y = limitPosition(x, s.width), limitPosition(y, s.height)
	column, row := int(x), int(y)
	nextColumn, nextRow := min(column+1, s.width-1), min(row+1, s.height-1)
	partX, partY := x-float64(column), y-float64(row)
	above, below := s.values[row*s.width:][:s.width], s.values[nextRow*s.width:][:s.width]
	top := float64((1-partX)*float64(above[column])) + float64(partX*float64(above[nextColumn]))
	bottom := float64((1-partX)*float64(below[column])) + float64(partX*float64(below[nextColumn]))
	return float64((1-partY)*top) + float64(partY*bottom)
}

// sum returns the sum of the values above a position and to the left of it. Outside the plane, the function uses a reflection.
//
// Parameters:
//   - x, y: the position.
func (s *equationSource) sum(x, y float64) float64 {
	if !s.load() {
		return 0
	}
	if !s.added {
		s.addValues()
	}
	position := func(v float64, size int) int {
		if !(v > float64(-size)) {
			return -size
		}
		return int(math.RoundToEven(min(v, float64(2*size))))
	}
	return s.sumAt(position(x, s.width), position(y, s.height))
}

// addValues calculates the sums.
func (s *equationSource) addValues() {
	if s.sums == nil {
		s.sums = make([]float64, s.width*s.height)
	}
	for y := range s.height {
		row, sum := s.sums[y*s.width:][:s.width], 0.0
		for x, v := range s.values[y*s.width:][:s.width] {
			sum += float64(v)
			row[x] = sum
		}
		if y > 0 {
			for x, v := range s.sums[(y-1)*s.width:][:s.width] {
				row[x] += v
			}
		}
	}
	s.added = true
}

// sumAt is [equationSource.sum] for a position without fractions.
//
// Parameters:
//   - x, y: the position.
func (s *equationSource) sumAt(x, y int) float64 {
	right, bottom := s.width-1, s.height-1
	switch {
	case x > right:
		return 2*s.sumAt(right, y) - s.sumAt(2*right-x, y)
	case y > bottom:
		return 2*s.sumAt(x, bottom) - s.sumAt(x, 2*bottom-y)
	case x == -1 || x >= 0 && y == -1:
		return 0
	case x < 0:
		return -s.sumAt(-x-2, y)
	case y < 0:
		return -s.sumAt(x, -y-2)
	}
	return s.sums[y*s.width+x]
}
