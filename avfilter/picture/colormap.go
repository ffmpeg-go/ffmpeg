// colors from two pictures of color patches
// Copyright (c) 2022 Paul B Mahol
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

// Ported to Go from libavfilter/vf_colormap.c in FFmpeg 9.1.

package picture

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "colormap", Description: "Apply custom Color Maps to video stream.", Timeline: avfilter.InternalTimeline,
		Commands: avfilter.AllOptions,
		Options:  []string{"patch_size", "nb_patches", "type", "kernel"},
		Inputs: []avfilter.Pad{
			{Name: "default", Type: avutil.MediaVideo}, {Name: "source", Type: avutil.MediaVideo}, {Name: "target", Type: avutil.MediaVideo},
		},
		Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			m := &patchMap{
				FormatFilter: pixels.NewFormatFilter(c, "gbrpf32 gbrapf32"), size: avfilter.OptionSize(o, "patch_size", [2]int{64, 64}),
				limit: o.Int("nb_patches", 0, 0, maxPatches), relative: o.NamedInt("type", 1, 0, 1, map[string]int{"relative": 0, "absolute": 1}) == 0,
			}
			m.weighted = o.NamedInt("kernel", 0, 0, 1, map[string]int{"euclidean": 0, "weuclidean": 1}) == 1
			return m, nil
		},
	})
}

// maxPatches is the largest number of patches.
const maxPatches = 64

// rgbColor contains the red, green and blue values.
type rgbColor [3]float32

// patchMap changes the colors of a video. It calculates a function that changes the colors of the patches in the second input to the colors
// of the patches in the third input.
type patchMap struct {
	pixels.FormatFilter
	avfilter.Synchronizer
	size     [2]int // The width and the height of a patch.
	limit    int    // The number of patches. Zero uses all patches of the first picture.
	relative bool   // The colors in the third input are differences.
	weighted bool   // The distance between two colors depends on the color.

	source, target [maxPatches]rgbColor
	count          int
	linear         [4]rgbColor  // The constant part, and the factors for the three values.
	radial         []rgbColor   // The factors for the distances to the colors of the patches, or nil.
	rows           [3][]float32 // The results for a row: red, green and blue.
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (m *patchMap) ConfigureOutput(out *avfilter.Link) error {
	input := avfilter.SyncInput{Level: 1, Before: avfilter.ExtensionStop, After: avfilter.ExtensionInfinity}
	err := m.Start(m.Context, avfilter.SyncOptions{RepeatLast: true}, m.makeFrame, input, input, input)
	out.TimeBase = m.TimeBase
	return err
}

// AcceptsAllSizes tells the link that the pictures with the patches can have any size.
func (m *patchMap) AcceptsAllSizes() {}

// makeFrame sends one picture to the output.
func (m *patchMap) makeFrame() error {
	in := m.Take(0)
	in.PTS = avutil.RescaleTime(m.PTS, m.TimeBase, m.Context.Outputs[0].TimeBase)
	count, sourceChanged := m.readPatches(m.Current(1), &m.source)
	if m.limit == 0 {
		m.limit = count
	}
	m.count = min(count, m.limit)
	if _, targetChanged := m.readPatches(m.Current(2), &m.target); sourceChanged || targetChanged {
		m.calculate()
	}
	if m.Context.Disabled {
		return m.Context.Outputs[0].Push(in)
	}
	return pixels.Edit(m.Context, in, func(frame *avutil.Frame) {
		for y := range frame.Height {
			g, b, r := pixels.PlaneRow[float32](frame, 0, y, frame.Width), pixels.PlaneRow[float32](frame, 1, y, frame.Width),
				pixels.PlaneRow[float32](frame, 2, y, frame.Width)
			m.changeRow(r, g, b)
		}
	})
}

// readPatches reads the color in the center of each patch.
//
// Parameters:
//   - frame: the picture with the patches.
//   - colors: receives the colors.
//
// The result is the number of patches in the picture. It also tells if a color changed.
func (m *patchMap) readPatches(frame *avutil.Frame, colors *[maxPatches]rgbColor) (count int, changed bool) {
	for y := m.size[1] / 2; y < frame.Height; y += m.size[1] {
		for x := m.size[0] / 2; x < frame.Width && count < maxPatches; x += m.size[0] {
			var color rgbColor
			for plane, i := range [3]int{1, 2, 0} {
				color[i] = pixels.PlaneRow[float32](frame, plane, y, frame.Width)[x]
			}
			changed = changed || color != colors[count]
			colors[count] = color
			count++
		}
	}
	return count, changed
}

// colorDistance returns the difference between two colors.
//
// Parameters:
//   - x, y: the colors.
//   - weighted: applies weights that depend on the colors.
func colorDistance(x, y rgbColor, weighted bool) float32 {
	r, g, b := x[0]-y[0], x[1]-y[1], x[2]-y[2]
	r, g, b = r*r, g*g, b*b
	if weighted {
		mean := float32((x[0] + y[0]) * 0.5)
		r, g, b = r*(2+mean), g*4, b*(3-mean)
	}
	return float32(math.Sqrt(float64(r + g + b)))
}

// calculate calculates the function from the patches.
func (m *patchMap) calculate() {
	source, target := m.source[:m.count], m.target
	if m.relative {
		for i, color := range source {
			for c, v := range color {
				target[i][c] += v
			}
		}
	}
	m.linear, m.radial = [4]rgbColor{}, nil
	if m.count > 4 {
		m.radial = make([]rgbColor, m.count)
	}
	for c := range 3 {
		m.linear[c+1][c] = 1
		if m.count == 1 {
			divisor := source[0][c]
			if max(divisor, -divisor) < 1e-6 {
				divisor = 1e-6
			}
			m.linear[c+1][c] = target[0][c] / divisor
			continue
		}
		equations, used := m.equations(c)
		results := make([]float64, len(equations))
		for i := range source {
			results[i] = float64(target[i][c])
		}
		if !solveEquations(equations, results) {
			continue
		}
		// With few patches, a color value uses the same factor for the other two color values, or it does not use them.
		linear := results[len(results)-len(used):]
		for i := range m.linear {
			m.linear[i][c] = 0
		}
		for i, values := range used {
			for _, v := range values {
				m.linear[v][c] = float32(linear[i])
			}
		}
		for i := range m.radial {
			m.radial[i][c] = float32(results[i])
		}
	}
}

// equations returns the linear equations for one color value.
//
// Parameters:
//   - c: the index of the color value.
//
// The second result shows where the last results of the equations go: each one has a list of the indexes in the field linear.
func (m *patchMap) equations(c int) (rows [][]float64, used [][]int) {
	source := m.source[:m.count]
	switch m.count {
	case 2:
		used = [][]int{{0}, {c + 1}}
	case 3:
		used = [][]int{{0}, {c + 1}, {(c+1)%3 + 1, (c+2)%3 + 1}}
	default:
		used = [][]int{{0}, {1}, {2}, {3}}
	}
	// linear returns the part of an equation for the linear factors.
	linear := func(color rgbColor) []float64 {
		row := []float64{1}
		for _, values := range used[1:] {
			var sum float32
			for _, v := range values {
				sum += color[v-1]
			}
			row = append(row, float64(sum))
		}
		return row
	}
	if m.count <= 4 {
		for _, color := range source {
			rows = append(rows, linear(color))
		}
		return rows, used
	}
	size := m.count + len(used)
	for range size {
		rows = append(rows, make([]float64, size))
	}
	for i, color := range source {
		for j := range i + 1 {
			distance := float64(colorDistance(color, source[j], m.weighted))
			rows[i][j], rows[j][i] = distance, distance
		}
		for j, v := range linear(color) {
			rows[i][m.count+j], rows[m.count+j][i] = v, v
		}
	}
	return rows, used
}

// solveEquations solves linear equations with the method of Gauss. The result tells if there is a solution.
//
// Parameters:
//   - rows: the factors. The function changes them.
//   - values: the right side of the equations. It receives the solution.
func solveEquations(rows [][]float64, values []float64) bool {
	for k := range rows {
		pivot := k
		for i := k + 1; i < len(rows); i++ {
			if math.Abs(rows[i][k]) > math.Abs(rows[pivot][k]) {
				pivot = i
			}
		}
		rows[k], rows[pivot] = rows[pivot], rows[k]
		values[k], values[pivot] = values[pivot], values[k]
		if rows[k][k] == 0 {
			return false
		}
		for i := k + 1; i < len(rows); i++ {
			factor := rows[i][k] / -rows[k][k]
			for j := k + 1; j < len(rows); j++ {
				rows[i][j] += float64(factor * rows[k][j])
			}
			values[i] += float64(factor * values[k])
		}
	}
	for k := len(rows) - 1; k >= 0; k-- {
		values[k] /= rows[k][k]
		for i := range k {
			values[i] -= float64(rows[i][k] * values[k])
		}
	}
	return true
}

// changeRow changes the colors in a row.
//
// Parameters:
//   - r, g, b: the values of the row.
func (m *patchMap) changeRow(r, g, b []float32) {
	in := [3][]float32{r, g, b}
	for c, row := range in {
		m.rows[c] = append(m.rows[c][:0], row...)
		l0, l1, l2, l3 := m.linear[0][c], m.linear[1][c], m.linear[2][c], m.linear[3][c]
		for x := range m.rows[c] {
			m.rows[c][x] = l0 + (float32(l1*r[x]) + float32(l2*g[x]) + float32(l3*b[x]))
		}
	}
	for i, factors := range m.radial {
		addDistances.Best(&m.rows, &in, &colorPoint{m.source[i], factors, m.weighted})
	}
	for c, row := range in {
		copy(row, m.rows[c])
	}
}

// colorPoint is one color of the patches. The distance from this color changes the result.
type colorPoint struct {
	color, factors rgbColor
	weighted       bool // The distance has weights that depend on the color.
}

// addDistances is the function that applies one color of the patches to a row.
var addDistances = kernel.New(addDistancesPlain)

// addDistancesPlain adds the product of the distance and the factors to each color of a row.
//
// Parameters:
//   - sums: the red, green and blue sums.
//   - in: the red, green and blue values of the row.
//   - point: the color.
func addDistancesPlain(sums, in *[3][]float32, point *colorPoint) {
	r, g, b := in[0], in[1], in[2]
	for x := range r {
		distance := colorDistance(rgbColor{r[x], g[x], b[x]}, point.color, point.weighted)
		for c, factor := range point.factors {
			sums[c][x] += float32(distance * factor)
		}
	}
}
