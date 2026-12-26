// blur with the edges of a second picture
// Copyright (c) 2021 Xuewei Meng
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

// Ported to Go from libavfilter/vf_guided.c in FFmpeg 9.1.

package picture

import (
	"slices"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "guided", Description: "Apply Guided filter.", Timeline: avfilter.InternalTimeline,
		Options: []string{"radius", "eps", "mode", "sub", "guidance", "planes"}, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			g := &guidedBlur{radius: o.Int("radius", 3, 1, 20), regular: float32(o.Float("eps", 0.01, 0, 1)), step: o.Int("sub", 4, 2, 64)}
			if o.NamedInt("mode", 0, 0, 1, map[string]int{"basic": 0, "fast": 1}) == 1 {
				g.radius = max(g.radius/g.step, 1)
			} else {
				g.step = 1
			}
			pads := []avfilter.Pad{{Name: "source", Type: avutil.MediaVideo}, {Name: "guidance", Type: avutil.MediaVideo}}
			if o.NamedInt("guidance", 0, 0, 1, map[string]int{"off": 0, "on": 1}) == 0 {
				pads = pads[:1]
			}
			c.SetInputs(pads)
			return &planeCombiner{
				FormatFilter: pixels.NewFormatFilter(c, withoutFormats(blurFormats, "yuv440p10", "yuva422p12", "yuva444p12")),
				planes:       o.Int("planes", 1, 0, 15), options: avfilter.SyncOptions{RepeatLast: true}, whole: g.blur,
				sync: []avfilter.SyncInput{
					{Level: 2, Before: avfilter.ExtensionInfinity, After: avfilter.ExtensionInfinity},
					{Level: 1, Before: avfilter.ExtensionInfinity, After: avfilter.ExtensionInfinity},
				},
			}, nil
		},
	})
}

// guidedBlur calculates a linear function for the square around each position. The function makes the second picture from the first
// one with the smallest error. If there is no second picture, the filter is a blur that keeps the edges.
type guidedBlur struct {
	radius  int
	regular float32 // Makes the factors of the linear functions smaller.
	step    int     // The filter calculates the functions only for each position with this step.
	padded  []float32
}

// blur changes a plane.
//
// Parameters:
//   - dst: receives the plane.
//   - inputs: the plane, and optionally the plane of the second picture.
//   - depth: the number of bits in a value.
func (g *guidedBlur) blur(dst pixels.RowSet, inputs []pixels.RowSet, depth int) {
	if depth > 8 {
		blurGuided[uint16](g, dst, inputs, depth)
	} else {
		blurGuided[uint8](g, dst, inputs, depth)
	}
}

// blurGuided is [guidedBlur.blur] for one type of values.
func blurGuided[T uint8 | uint16](g *guidedBlur, dst pixels.RowSet, inputs []pixels.RowSet, depth int) {
	limit := float32(int(1)<<depth - 1)
	src, second := inputs[0], inputs[len(inputs)-1]
	columns := len(avutil.View[T](src.Row(0)))
	width, height := (columns+g.step-1)/g.step, (src.Height+g.step-1)/g.step
	size := width * height
	memory := make([]float32, 6*size)
	part := func(i int) []float32 { return memory[i*size:][:size] }
	guide, target, square, product := part(0), part(1), part(2), part(3)
	for y := range height {
		a, b := avutil.View[T](src.Row(y*g.step)), avutil.View[T](second.Row(y*g.step))
		for x := range width {
			i, p, q := y*width+x, float32(a[x*g.step])/limit, float32(b[x*g.step])/limit
			guide[i], target[i], square[i], product[i] = p, q, p*p, p*q
		}
	}
	for _, values := range [][]float32{guide, target, square, product} {
		g.average(values, width)
	}
	factors, offsets := part(4), part(5)
	for i, mean := range guide {
		variance := square[i] - float32(mean*mean)
		covariance := product[i] - float32(mean*target[i])
		factors[i] = covariance / (variance + g.regular)
		offsets[i] = target[i] - float32(factors[i]*mean)
	}
	g.average(factors, width)
	g.average(offsets, width)
	for y := range dst.Height {
		row, in := avutil.View[T](dst.Row(y)), avutil.View[T](src.Row(y))
		start := y / g.step * width
		factors, offsets := factors[start:][:width], offsets[start:][:width]
		for x, v := range in[:len(row)] {
			// As in the C version on x86, a value out of the range loses its high bits.
			row[x] = T(int32(float32(factors[x/g.step]*float32(v)) + float32(offsets[x/g.step]*limit)))
		}
	}
}

// average replaces each value with the mean value of the square around it. The values at the border replace the values outside.
//
// The order of the additions has an effect on the result. Thus the function adds all values of the square in the same order as
// FFmpeg, but for a full row at the same time.
//
// Parameters:
//   - values: the values.
//   - width: the number of values in a row.
func (g *guidedBlur) average(values []float32, width int) {
	height, r := len(values)/width, g.radius
	stride := width + 2*r
	g.padded = slices.Grow(g.padded[:0], stride*height)[:stride*height]
	for y := range height {
		row, src := g.padded[y*stride:][:stride], values[y*width:][:width]
		copy(row[r:], src)
		for x := range r {
			row[x], row[r+width+x] = src[0], src[width-1]
		}
	}
	count := float32((2*r + 1) * (2*r + 1))
	for y := range height {
		sums := values[y*width:][:width]
		clear(sums)
		for down := y - r; down <= y+r; down++ {
			addSpans.Best(sums, g.padded[min(max(down, 0), height-1)*stride:][:stride])
		}
		for x := range sums {
			sums[x] /= count
		}
	}
}

// addSpans is the function that adds neighbors in a row.
var addSpans = kernel.New(addSpansPlain)

// addSpansPlain adds the values of a row to each sum: the value at the index of the sum and all values after it that are in the row
// for the last sum too.
//
// Parameters:
//   - sums: receives the sums.
//   - row: the values. Its length is the number of sums plus the number of additional values for each sum.
func addSpansPlain(sums, row []float32) {
	count := len(row) - len(sums) + 1
	for x := range sums {
		sum := sums[x]
		for _, v := range row[x:][:count] {
			sum += v
		}
		sums[x] = sum
	}
}
