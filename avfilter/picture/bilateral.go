// blur that keeps the edges
// Copyright (c) 2017 Ming Yang
// Copyright (c) 2019 Paul B Mahol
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

// Ported to Go from libavfilter/vf_bilateral.c in FFmpeg 9.1.

package picture

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "bilateral", Description: "Apply Bilateral filter.", Options: []string{"sigmaS", "sigmaR", "planes"},
		Commands: avfilter.AllOptions,
		Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &bilateral{
				FormatFilter: pixels.NewFormatFilter(c, "yuva444p yuv444p yuv440p yuvj444p yuvj440p yuva422p yuv422p yuva420p yuv420p yuvj422p yuvj420p "+
					"yuvj411p yuv411p yuv410p yuv420p9 yuv422p9 yuv444p9 yuv420p10 yuv422p10 yuv444p10 yuv420p12 yuv422p12 yuv444p12 yuv440p12 "+
					"yuv420p14 yuv422p14 yuv444p14 yuv420p16 yuv422p16 yuv444p16 yuva420p9 yuva422p9 yuva444p9 yuva420p10 yuva422p10 yuva444p10 "+
					"yuva420p16 yuva422p16 yuva444p16 gbrp gbrp9 gbrp10 gbrp12 gbrp14 gbrp16 gbrap gbrap10 gbrap12 gbrap16 gray gray9 gray10 gray12 gray14 gray16"),
				distance: float32(o.Float("sigmaS", 0.1, 0, 512)), difference: float32(o.Float("sigmaR", 0.1, 0, 1)), planes: o.Int("planes", 1, 0, 15),
			}, nil
		},
	})
}

// bilateral blurs a picture. Two adjacent pixels have less effect on each other if their values are different.
type bilateral struct {
	pixels.FormatFilter
	distance   float32 // The strength of the blur in the full picture.
	difference float32 // The strength of the blur for different values.
	planes     int

	alpha   float32
	factors []float32 // The effect of the previous pixel for each difference.

	values, blurred  []float32 // The full plane after the first step, and after the second step.
	weights, factor  []float32 // The sums of the weights for values and blurred.
	valueRow, weight []float32 // The state of the pass from the bottom to the top.
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (b *bilateral) ConfigureInput(in *avfilter.Link) error {
	levels := 1 << in.PixelFormat.Descriptor().Component[0].Depth
	inverse := 1 / float32(b.difference*float32(levels-1))
	b.alpha = libm.Exp32(-float32(math.Sqrt2) / b.distance)
	b.factors = make([]float32, levels)
	for i := range b.factors {
		b.factors[i] = b.alpha * libm.Exp32(float32(-i)*inverse)
	}
	size := in.Width * in.Height
	for _, buffer := range []*[]float32{&b.values, &b.blurred, &b.weights, &b.factor} {
		*buffer = make([]float32, size)
	}
	b.valueRow, b.weight = make([]float32, in.Width), make([]float32, in.Width)
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (b *bilateral) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Edit(b.Context, frame, func(frame *avutil.Frame) {
		for plane, rows := range pixels.PlaneRows(frame) {
			switch {
			case b.planes>>plane&1 == 0:
			case len(b.factors) > 256:
				blurSimilar[uint16](b, rows)
			default:
				blurSimilar[uint8](b, rows)
			}
		}
	})
}

// blurSimilar blurs a plane.
//
// Parameters:
//   - b: the filter.
//   - rows: the plane.
func blurSimilar[T uint8 | uint16](b *bilateral, rows pixels.RowSet) {
	width := len(avutil.View[T](rows.Row(0)))
	row := func(y int) []T { return avutil.View[T](rows.Row(y)) }
	part := func(plane []float32, y int) []float32 { return plane[y*width:][:width] }
	for y := range rows.Height {
		blurRow(b, row(y), part(b.values, y), part(b.weights, y))
	}

	copy(b.blurred, b.values[:width])
	copy(b.factor, b.weights[:width])
	for y := 1; y < rows.Height; y++ {
		mixSimilar(b, row(y), row(y-1), part(b.blurred, y), part(b.values, y), part(b.blurred, y-1))
		mixSimilar(b, row(y), row(y-1), part(b.factor, y), part(b.weights, y), part(b.factor, y-1))
	}

	last := rows.Height - 1
	values, weights := b.valueRow[:width], b.weight[:width]
	copy(values, part(b.values, last))
	copy(weights, part(b.weights, last))
	for y := last; y >= 0; y-- {
		if y < last {
			mixSimilar(b, row(y), row(y+1), values, part(b.values, y), values)
			mixSimilar(b, row(y), row(y+1), weights, part(b.weights, y), weights)
		}
		blurred, factor := part(b.blurred, y), part(b.factor, y)
		for x := range blurred {
			blurred[x] = float32(blurred[x]+values[x]) / float32(factor[x]+weights[x])
		}
	}
	for y := range rows.Height {
		blurred := part(b.blurred, y)
		for x := range row(y) {
			row(y)[x] = T(math.RoundToEven(float64(blurred[x])))
		}
	}
}

// blurRow blurs a row in the two directions.
//
// Parameters:
//   - b: the filter.
//   - row: the row.
//   - values: receives the sum of the two results.
//   - weights: receives the sum of the weights.
func blurRow[T uint8 | uint16](b *bilateral, row []T, values, weights []float32) {
	rest := 1 - b.alpha
	previous, value, weight := row[0], float32(row[0]), float32(1)
	values[0], weights[0] = value, weight
	for x := 1; x < len(row); x++ {
		factor := b.factors[max(row[x], previous)-min(row[x], previous)]
		previous = row[x]
		value = float32(rest*float32(previous)) + float32(factor*value)
		weight = rest + float32(factor*weight)
		values[x], weights[x] = value, weight
	}
	last := len(row) - 1
	value, weight = float32(previous), 1
	values[last] += value
	weights[last]++
	for x := last - 1; x >= 0; x-- {
		factor := b.factors[max(row[x], previous)-min(row[x], previous)]
		previous = row[x]
		value = float32(rest*float32(previous)) + float32(factor*value)
		weight = rest + float32(factor*weight)
		values[x] += value
		weights[x] += weight
	}
}

// mixSimilar mixes a row with the row before it.
//
// Parameters:
//   - b: the filter.
//   - row, previous: the pixels of the two rows. They select the factors.
//   - dst: receives the result.
//   - current: the values of the row.
//   - old: the result for the row before.
func mixSimilar[T uint8 | uint16](b *bilateral, row, previous []T, dst, current, old []float32) {
	rest := 1 - b.alpha
	factors := b.factors
	previous, dst, current, old = previous[:len(row)], dst[:len(row)], current[:len(row)], old[:len(row)]
	for x, v := range row {
		dst[x] = float32(rest*current[x]) + float32(factors[max(v, previous[x])-min(v, previous[x])]*old[x])
	}
}
