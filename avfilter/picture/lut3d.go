// change colors with a lookup table
// Copyright (c) 2013 Clément Bœsch
// Copyright (c) 2018 Paul B Mahol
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

// Ported to Go from libavfilter/vf_lut3d.c in FFmpeg 9.1.

package picture

import (
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	const formats = rgbFormats + planarFloatRGB
	avfilter.Register(&avfilter.Descriptor{
		Name: "lut1d", Description: "Adjust colors using a 1D LUT.", Options: []string{"file", "interp"},
		Commands: avfilter.AllOptions,
		Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			t, err := readColorTable(o.String("file", ""), 1)
			method := avutil.Choice(o, "interp", curveLinear, map[string]curveMethod{
				"nearest": curveNearest, "linear": curveLinear, "cubic": curveCubic, "cosine": curveCosine, "spline": curveSpline,
			})
			return &curveFilter{colorFilter: colorFilter{pixels.NewFormatFilter(c, formats), &curveTable{t, method}}}, err
		},
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "lut3d", Description: "Adjust colors using a 3D LUT.", Options: []string{"file", "clut", "interp"},
		Commands: avfilter.Except("file"),
		Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			o.NamedInt("clut", 1, 0, 1, clutNames) // As in FFmpeg, the option has no effect.
			t, err := readColorTable(o.String("file", ""), 3)
			return &cubeFilter{pixels.NewFormatFilter(c, formats), cubeTable{colorTable: t, method: parseCubeMethod(o)}}, err
		},
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "haldclut", Description: "Adjust colors using a Hald CLUT.",
		Options:  append([]string{"clut", "interp"}, avfilter.SyncOptionNames...),
		Timeline: avfilter.InternalTimeline,
		Inputs:   []avfilter.Pad{{Name: "main", Type: avutil.MediaVideo}, {Name: "clut", Type: avutil.MediaVideo}},
		Outputs:  avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &haldTable{
				FormatFilter: pixels.NewFormatFilter(c, formats), options: avfilter.ParseSyncOptions(o),
				all: o.NamedInt("clut", 1, 0, 1, clutNames) != 0, cubeTable: cubeTable{method: parseCubeMethod(o)},
			}, nil
		},
	})
}

// clutNames has the names of the values of the option "clut".
var clutNames = map[string]int{"first": 0, "all": 1}

// finite replaces a number that is infinite or that is not a number.
//
// Parameters:
//   - v: the number.
func finite(v float32) float32 {
	if v != v {
		return 0
	}
	return min(max(v, -math.MaxFloat32), math.MaxFloat32)
}

// curveMethod tells how a [curveTable] calculates the values between two points.
type curveMethod int

const (
	curveNearest curveMethod = iota
	curveLinear
	curveCosine
	curveCubic
	curveSpline
)

// curveTable changes each channel with its curve in a table with one dimension.
type curveTable struct {
	*colorTable
	method curveMethod
}

// at returns the value of a curve.
//
// Parameters:
//   - channel: the index of the channel.
//   - x: the position. The number 1 is the distance between two points.
func (c *curveTable) at(channel int, x float32) float32 {
	last := c.size - 1
	point := func(i int) float32 { return c.points[min(max(i, 0), last)][channel] }
	if c.method == curveNearest {
		return point(int(float64(x) + 0.5))
	}
	i := int(x)
	part := x - float32(i)
	a, b := point(i), point(i+1)
	switch c.method {
	case curveLinear:
		return mix(a, b, part)
	case curveCosine:
		return mix(a, b, (1-libm.Cos32(float32(float64(part)*math.Pi)))*0.5)
	}
	before, after := point(i-1), point(min(i+1, last)+1)
	if c.method == curveCubic {
		square := part * part
		cubic := after - b - before + a
		return float32(float32(cubic*part)*square) + float32((before-a-cubic)*square) + float32((b-before)*part) + a
	}
	slope := float32(0.5 * (b - before))
	bend := before - float32(2.5*a) + float32(2*b) - float32(0.5*after)
	cubic := float32(0.5*(after-before)) + float32(1.5*(a-b))
	return float32((float32((float32(cubic*part)+bend)*part)+slope)*part) + a
}

// changeColors implements [colorChanger].
func (c *curveTable) changeColors(r, g, b []float32, limit float32) {
	last := float32(c.size - 1)
	for channel, row := range [][]float32{r, g, b} {
		factor := c.scale[channel] / limit * last
		for i, v := range row {
			row[i] = c.at(channel, min(max(finite(v)*factor, 0), last)) * limit
		}
	}
}

// curveFilter is the filter lut1d. For integers, it calculates the new value of each input value only one time.
type curveFilter struct {
	colorFilter
	tables [4]*pixels.Table
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (f *curveFilter) ConfigureInput(in *avfilter.Link) error {
	depth := in.PixelFormat.Descriptor().Component[0].Depth
	if depth == 32 {
		return nil
	}
	limit := 1<<depth - 1
	values := make([]float32, 3*(limit+1))
	rows := [3][]float32{}
	for i := range rows {
		rows[i] = values[i*(limit+1):][:limit+1]
		for v := range rows[i] {
			rows[i][v] = float32(v)
		}
	}
	f.colors.changeColors(rows[0], rows[1], rows[2], float32(limit))
	for i, row := range rows {
		f.tables[i] = pixels.NewTable(depth, func(v int) int {
			return min(max(int(pixels.ToInt32(float64(row[min(v, limit)]))), 0), limit)
		})
	}
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (f *curveFilter) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	if f.tables[0] == nil {
		return f.colorFilter.FilterFrame(in, frame)
	}
	return pixels.Edit(f.Context, frame, func(frame *avutil.Frame) { pixels.ApplyTables(frame, f.tables) })
}

// cubeMethod tells how a [cubeTable] calculates the colors between the points.
type cubeMethod int

const (
	cubeNearest cubeMethod = iota
	cubeTrilinear
	cubeTetrahedral
	cubePyramid
	cubePrism
)

// parseCubeMethod reads the option "interp".
//
// Parameters:
//   - o: the options.
func parseCubeMethod(o *avutil.Options) cubeMethod {
	return avutil.Choice(o, "interp", cubeTetrahedral, map[string]cubeMethod{
		"nearest": cubeNearest, "trilinear": cubeTrilinear, "tetrahedral": cubeTetrahedral, "pyramid": cubePyramid, "prism": cubePrism,
	})
}

// cubeTable changes colors with a table that has three dimensions.
type cubeTable struct {
	*colorTable
	method cubeMethod
	// fused tells the version with vectors to round only one time after a multiplication and an addition. The assembly
	// code of FFmpeg does this, but only for some formats.
	fused bool
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (c *cubeTable) ConfigureInput(in *avfilter.Link) error {
	d := in.PixelFormat.Descriptor()
	c.fused = d.Flags&avutil.PixelPlanar != 0 && d.Component[0].Depth >= 16
	return nil
}

// cubeFilter is the filter lut3d.
type cubeFilter struct {
	pixels.FormatFilter
	cubeTable
}

// FilterFrame implements [avfilter.FrameFilter].
func (c *cubeFilter) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	frame.SideData = frame.SideData.WithoutColor()
	return pixels.Edit(c.Context, frame, func(frame *avutil.Frame) { changePicture(frame, c) })
}

// changeColors implements [colorChanger].
func (c *cubeTable) changeColors(r, g, b []float32, limit float32) {
	last, unit := float32(c.size-1), 1/limit
	for i, row := range [][]float32{r, g, b} {
		if limit == 1 {
			for x, v := range row {
				row[x] = finite(v)
			}
		}
		if c.curves != nil {
			for x, v := range row {
				row[x] = c.curves[i].at(v * unit)
			}
			scaleRow.Best(row, 1, c.scale[i]*last, last)
		} else {
			scaleRow.Best(row, unit, c.scale[i]*last, last)
		}
	}
	if c.method == cubeTetrahedral {
		tetrahedralRow.Best(c, r, g, b, limit)
		return
	}
	if c.method == cubeNearest {
		index := func(v float32) int { return int(float64(v) + 0.5) }
		for i := range r {
			p := &c.points[(index(r[i])*c.size+index(g[i]))*c.size+index(b[i])]
			r[i], g[i], b[i] = p[0]*limit, p[1]*limit, p[2]*limit
		}
		return
	}
	interpolate := map[cubeMethod]func(*cubeCell, int) float32{
		cubeTrilinear: (*cubeCell).trilinear, cubePyramid: (*cubeCell).pyramid, cubePrism: (*cubeCell).prism,
	}[c.method]
	cell := &cubeCell{}
	for i := range r {
		cell.find(c, r[i], g[i], b[i])
		r[i], g[i], b[i] = interpolate(cell, 0)*limit, interpolate(cell, 1)*limit, interpolate(cell, 2)*limit
	}
}

// The parts of the filters that have versions with vectors.
var (
	scaleRow       = kernel.New(scaleRowPlain)
	tetrahedralRow = kernel.New(tetrahedralRowPlain)
)

// scaleRowPlain multiplies the values of a row by two factors, and moves them into a range that starts at zero.
//
// Parameters:
//   - row: the values.
//   - first, second: the factors.
//   - limit: the end of the range.
func scaleRowPlain(row []float32, first, second, limit float32) {
	for i, v := range row {
		row[i] = min(max(float32(v*first)*second, 0), limit)
	}
}

// steps returns the distances to the next point in each dimension. A distance is 0 at the end of the table.
//
// Parameters:
//   - i, j, k: the indexes of the point.
func (c *cubeTable) steps(i, j, k int) (r, g, b int) {
	if i+1 < c.size {
		r = c.size * c.size
	}
	if j+1 < c.size {
		g = c.size
	}
	if k+1 < c.size {
		b = 1
	}
	return r, g, b
}

// tetrahedron has 4 points of a table and their weights.
type tetrahedron struct {
	points  [4]*[4]float32
	weights [4]float32
}

// find selects the points for a position: the two ends of the diagonal of a cell, and two points between them.
//
// Parameters:
//   - c: the table.
//   - r, g, b: the position.
func (t *tetrahedron) find(c *cubeTable, r, g, b float32) {
	i, j, k := int(r), int(g), int(b)
	r, g, b = r-float32(i), g-float32(j), b-float32(k)
	start := (i*c.size+j)*c.size + k
	stepR, stepG, stepB := c.steps(i, j, k)

	// The path from the start to the end of the diagonal goes first in the direction with the largest part.
	end := start + stepR + stepG + stepB
	first, second := start, end
	var high, middle, low float32
	if r > g {
		switch {
		case g > b:
			first, second, high, middle, low = first+stepR, second-stepB, r, g, b
		case r > b:
			first, second, high, middle, low = first+stepR, second-stepG, r, b, g
		default:
			first, second, high, middle, low = first+stepB, second-stepG, b, r, g
		}
	} else {
		switch {
		case b > g:
			first, second, high, middle, low = first+stepB, second-stepR, b, g, r
		case b > r:
			first, second, high, middle, low = first+stepG, second-stepR, g, b, r
		default:
			first, second, high, middle, low = first+stepG, second-stepB, g, r, b
		}
	}
	t.points = [4]*[4]float32{&c.points[start], &c.points[first], &c.points[second], &c.points[end]}
	t.weights = [4]float32{1 - high, high - middle, middle - low, low}
}

// tetrahedralRowPlain calculates the colors of a row with the method [cubeTetrahedral].
//
// Parameters:
//   - c: the table.
//   - rs, gs, bs: the positions in the table. The function replaces them with the colors.
//   - limit: the factor for the colors.
func tetrahedralRowPlain(c *cubeTable, rs, gs, bs []float32, limit float32) {
	var t tetrahedron
	for i := range rs {
		t.find(c, rs[i], gs[i], bs[i])
		sum := func(channel int) float32 {
			return float32(t.weights[0]*t.points[0][channel]) + float32(t.weights[1]*t.points[1][channel]) +
				float32(t.weights[2]*t.points[2][channel]) + float32(t.weights[3]*t.points[3][channel])
		}
		rs[i], gs[i], bs[i] = sum(0)*limit, sum(1)*limit, sum(2)*limit
	}
}

// cubeCell is the part of a table between 8 points, and a position in it.
type cubeCell struct {
	// corners are the colors at the points. The bits of the index are the positions in the dimensions R (4), G (2) and B (1).
	corners [8]*[4]float32
	r, g, b float32 // The position, from 0 to 1.
}

// find selects the cell that contains a position.
//
// Parameters:
//   - c: the table.
//   - r, g, b: the position.
func (t *cubeCell) find(c *cubeTable, r, g, b float32) {
	i, j, k := int(r), int(g), int(b)
	t.r, t.g, t.b = r-float32(i), g-float32(j), b-float32(k)
	start := (i*c.size+j)*c.size + k
	stepR, stepG, stepB := c.steps(i, j, k)
	for n, edge := range [4]int{start, start + stepG, start + stepR, start + stepR + stepG} {
		t.corners[2*n], t.corners[2*n+1] = &c.points[edge], &c.points[edge+stepB]
	}
}

// trilinear interpolates in each dimension.
//
// Parameters:
//   - i: the index of the channel.
func (t *cubeCell) trilinear(i int) float32 {
	p := &t.corners
	first := mix(mix(p[0][i], p[4][i], t.r), mix(p[2][i], p[6][i], t.r), t.g)
	second := mix(mix(p[1][i], p[5][i], t.r), mix(p[3][i], p[7][i], t.r), t.g)
	return mix(first, second, t.b)
}

// pyramid interpolates in one of three pyramids. The base of each pyramid is a side of the cell.
//
// Parameters:
//   - i: the index of the channel.
func (t *cubeCell) pyramid(i int) float32 {
	p := func(n int) float32 { return t.corners[n][i] }
	sum := func(r, g, b, twist, x, y float32) float32 {
		return p(0) + float32(r*t.r) + float32(g*t.g) + float32(b*t.b) + float32(float32(twist*x)*y)
	}
	switch {
	case t.g > t.r && t.b > t.r:
		return sum(p(7)-p(3), p(2)-p(0), p(1)-p(0), p(3)-p(1)-p(2)+p(0), t.g, t.b)
	case t.r > t.g && t.b > t.g:
		return sum(p(4)-p(0), p(7)-p(5), p(1)-p(0), p(5)-p(1)-p(4)+p(0), t.r, t.b)
	}
	return sum(p(4)-p(0), p(2)-p(0), p(7)-p(6), p(6)-p(4)-p(2)+p(0), t.r, t.g)
}

// prism interpolates in one of two prisms. The diagonal between R and B divides the cell.
//
// Parameters:
//   - i: the index of the channel.
func (t *cubeCell) prism(i int) float32 {
	p := func(n int) float32 { return t.corners[n][i] }
	sum := func(b, r, blueGreen, redGreen float32) float32 {
		return p(0) + float32(b*t.b) + float32(r*t.r) + float32((p(2)-p(0))*t.g) +
			float32(float32(blueGreen*t.b)*t.g) + float32(float32(redGreen*t.r)*t.g)
	}
	if t.b > t.r {
		return sum(p(1)-p(0), p(5)-p(1), p(0)-p(2)-p(1)+p(3), p(1)-p(3)-p(5)+p(7))
	}
	return sum(p(5)-p(4), p(4)-p(0), p(4)-p(6)-p(5)+p(7), p(0)-p(2)-p(4)+p(6))
}

// haldTable is the filter haldclut. The second input is a picture that has the colors of the table.
type haldTable struct {
	avfilter.Synchronizer
	pixels.FormatFilter
	cubeTable
	options avfilter.SyncOptions
	all     bool // Read the table again from each picture.
	level   int  // The cube root of the width of the picture with the table.
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (h *haldTable) ConfigureOutput(out *avfilter.Link) error {
	main, table := h.FormatFilter.Context.Inputs[0], h.FormatFilter.Context.Inputs[1]
	out.Width, out.Height, out.TimeBase = main.Width, main.Height, main.TimeBase
	width := min(table.Width, table.Height)
	h.level = 1
	for h.level*h.level*h.level < width {
		h.level++
	}
	if h.level*h.level*h.level != width {
		return fmt.Errorf("the size of a Hald CLUT must be the cube of an integer, and not %d", width)
	}
	h.colorTable = nil
	return h.StartPair(h.FormatFilter.Context, h.options, h.apply)
}

// apply sends one picture to the output.
func (h *haldTable) apply() error {
	main, second := h.TakePair()
	if second == nil {
		return h.FormatFilter.Context.Outputs[0].Push(main)
	}
	if h.all || h.colorTable == nil {
		if err := h.read(second); err != nil {
			main.Release()
			return err
		}
	}
	main.SideData = main.SideData.WithoutColor()
	return pixels.Edit(h.FormatFilter.Context, main, func(frame *avutil.Frame) { changePicture(frame, h) })
}

// read gets the table from a picture.
//
// Parameters:
//   - frame: the picture.
func (h *haldTable) read(frame *avutil.Frame) error {
	t, err := newColorTable(h.level*h.level, 3)
	if err != nil {
		return err
	}
	h.colorTable = t
	switch depth := frame.PixelFormat.Descriptor().Component[0].Depth; {
	case depth == 32:
		readHald[float32](h, frame, 1)
	case depth > 8:
		readHald[uint16](h, frame, float32(int(1)<<depth-1))
	default:
		readHald[uint8](h, frame, math.MaxUint8)
	}
	return nil
}

// readHald copies the colors of a picture to a table. The red value changes from each pixel to the next one.
//
// Parameters:
//   - h: the filter.
//   - frame: the picture.
//   - limit: the largest value.
func readHald[T pixels.Value](h *haldTable, frame *avutil.Frame, limit float32) {
	size, i := h.size, 0
	width := h.level * h.level * h.level
	eachRGBRow(frame, func(row rgbRow[T]) {
		for x := 0; x < width*row.step && i < len(h.points); x += row.step {
			index := (i%size*size+i/size%size)*size + i/size/size
			h.points[index] = [4]float32{float32(row.r[x]) / limit, float32(row.g[x]) / limit, float32(row.b[x]) / limit}
			i++
		}
	})
}
