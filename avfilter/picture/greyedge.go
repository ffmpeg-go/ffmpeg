// correction of the color of the light
// Copyright (c) 2018 Mina Sami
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

// Ported to Go from libavfilter/vf_colorconstancy.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "greyedge", Description: "Estimates scene illumination by grey edge assumption.", Timeline: avfilter.GenericTimeline,
		Options: []string{"difford", "minknorm", "sigma"}, Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			g := &grayEdge{FormatFilter: pixels.NewFormatFilter(c, "gbrp"), order: o.Int("difford", 1, 0, 2), norm: o.Int("minknorm", 1, 0, 20)}
			sigma := o.Float("sigma", 1, 0, 1024)
			radius := int(math.Floor(float64(3*sigma) + 0.5))
			if radius == 0 && g.order > 0 {
				return nil, errors.New("the option sigma is too small for the derivatives")
			}
			g.kernels = gaussianDerivatives(sigma, 2*radius+1, g.order)
			return g, nil
		},
	})
}

// grayEdge estimates the color of the light from the differences between pixels that are near each other. In a scene with white
// light, the mean difference is the same for the three colors.
type grayEdge struct {
	pixels.FormatFilter
	order   int // The order of the derivatives.
	norm    int // The exponent for the mean value. Zero selects the largest difference.
	kernels [][]float64

	padded        []float64
	across, whole []float64 // The plane after the filter for the rows, and after the two filters.
	magnitude     []float64
}

// gaussianDerivatives returns the factors for a Gaussian blur and its derivatives.
//
// Parameters:
//   - sigma: the standard deviation of the Gaussian function.
//   - size: the number of factors.
//   - order: the highest order of the derivatives.
func gaussianDerivatives(sigma float64, size, order int) [][]float64 {
	kernels := make([][]float64, order+1)
	for i := range kernels {
		kernels[i] = make([]float64, size)
	}
	if sigma == 0 {
		kernels[0][0] = 1
		return kernels
	}
	divide := func(values []float64, divisor float64) {
		for i := range values {
			values[i] /= divisor
		}
	}
	square := float64(sigma * sigma)
	blur, sum := kernels[0], 0.0
	for i := range blur {
		x := kernelPosition(size, i)
		blur[i] = libm.Exp(-float64(x*x)/(2*square)) / (math.Sqrt(2*math.Pi) * sigma)
		sum += blur[i]
	}
	divide(blur, sum)
	if order >= 1 {
		first, sum := kernels[1], 0.0
		for i := range first {
			x := kernelPosition(size, i)
			first[i] = float64(-(x / square) * blur[i])
			sum += float64(first[i] * x)
		}
		divide(first, sum)
	}
	if order >= 2 {
		second, sum := kernels[2], 0.0
		for i := range second {
			x := kernelPosition(size, i)
			second[i] = float64((float64(x*x)/float64(square*square) - 1/square) * blur[i])
			sum += second[i]
		}
		moment := 0.0
		for i := range second {
			x := kernelPosition(size, i)
			second[i] -= sum / float64(size)
			moment += float64(0.5 * x * x * second[i])
		}
		divide(second, moment)
	}
	return kernels
}

// kernelPosition returns the distance of a factor from the position of the result. As in FFmpeg, the center of the factors is not at
// this position.
//
// Parameters:
//   - size: the number of factors.
//   - index: the index of the factor.
func kernelPosition(size, index int) float64 { return float64(index - size>>2) }

// FilterFrame implements [avfilter.FrameFilter].
func (g *grayEdge) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Edit(g.Context, frame, func(frame *avutil.Frame) {
		planes := pixels.PlaneRows(frame)
		var light [3]float64
		length := 0.0
		for i := range light {
			light[i] = g.estimate(planes[i])
			length += float64(light[i] * light[i])
		}
		length = math.Sqrt(length)
		for i, plane := range planes[:3] {
			part := light[i] / length
			if length == 0 || part == 0 {
				part = 1
			}
			divisor := float64(part * 1.73205080757)
			table := pixels.NewTable(8, func(v int) int { return int(min(float64(v)/divisor+0.5, 255)) })
			for y := range plane.Height {
				table.Apply(plane.Row(y), 1)
			}
		}
	})
}

// estimate returns the mean difference in a plane.
//
// Parameters:
//   - plane: the plane.
func (g *grayEdge) estimate(plane pixels.RowSet) float64 {
	size := plane.Width * plane.Height
	for _, values := range []*[]float64{&g.across, &g.whole, &g.magnitude} {
		*values = slices.Grow((*values)[:0], size)[:size]
	}
	if g.order == 0 {
		g.convolve(plane, 0, 0)
		copy(g.magnitude, g.whole)
		return g.mean(plane)
	}
	clear(g.magnitude)
	add := func(factor float64) {
		for i, v := range g.whole {
			g.magnitude[i] += float64(factor * float64(v*v))
		}
	}
	g.convolve(plane, g.order, 0)
	add(1)
	if g.order == 2 {
		g.convolve(plane, 1, 1)
		add(4)
	}
	g.convolve(plane, 0, g.order)
	add(1)
	for i, v := range g.magnitude {
		g.magnitude[i] = math.Sqrt(v)
	}
	return g.mean(plane)
}

// mean returns the mean value of the magnitudes. It ignores the pixels with the largest value, because their correct value is not known.
//
// Parameters:
//   - plane: the plane.
func (g *grayEdge) mean(plane pixels.RowSet) float64 {
	result := 0.0
	g.magnitude[0] = 0 // FFmpeg replaces this value with the result.
	for y := range plane.Height {
		row := g.magnitude[y*plane.Width:][:plane.Width]
		for x, v := range plane.Row(y) {
			switch {
			case v == 255:
			case g.norm == 0:
				result = max(result, math.Abs(row[x]))
			case g.norm == 1:
				result += math.Abs(row[x] / 255)
			default:
				result += math.Pow(math.Abs(row[x]/255), float64(g.norm))
			}
		}
	}
	if g.norm > 1 {
		return math.Pow(result, 1/float64(g.norm))
	}
	return result
}

// convolve writes the derivative of a plane to g.whole.
//
// Parameters:
//   - plane: the plane.
//   - across, down: the orders of the derivative in the two directions.
func (g *grayEdge) convolve(plane pixels.RowSet, across, down int) {
	width, height, size := plane.Width, plane.Height, len(g.kernels[0])
	before := size >> 2 // The number of values before the position of the result.
	g.padded = slices.Grow(g.padded[:0], width+size-1)[:width+size-1]
	clear(g.across)
	for y := range height {
		row := plane.Row(y)
		for i := range g.padded {
			g.padded[i] = float64(row[min(max(i-before, 0), width-1)])
		}
		addProducts.Best(g.across[y*width:][:width], g.padded, g.kernels[across])
	}
	clear(g.whole)
	for y := range height {
		sums := g.whole[y*width:][:width]
		for i := range size {
			row := min(max(y+i-before, 0), height-1)
			addProducts.Best(sums, g.across[row*width:][:width], g.kernels[down][i:][:1])
		}
	}
}

// addProducts is the function that multiplies neighbors in a row by factors.
var addProducts = kernel.New(addProductsPlain)

// addProductsPlain adds products to each sum. The first factor is for the value at the index of the sum, and the other factors are for
// the values after it.
//
// Parameters:
//   - sums: receives the sums.
//   - row: the values. Its length is the number of sums plus the number of factors minus one.
//   - factors: the factors.
func addProductsPlain(sums, row, factors []float64) {
	for x := range sums {
		sum := sums[x]
		for i, v := range row[x:][:len(factors)] {
			sum += float64(v * factors[i])
		}
		sums[x] = sum
	}
}
