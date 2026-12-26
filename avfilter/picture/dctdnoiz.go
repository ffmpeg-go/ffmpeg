// The filter dctdnoiz.
// Copyright (c) 2013-2014 Clément Bœsch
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

// Ported to Go from libavfilter/vf_dctdnoiz.c in FFmpeg 9.1.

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
	avfilter.Register(&avfilter.Descriptor{
		Name: "dctdnoiz", Description: "Denoise frames using 2D DCT.", Options: []string{"sigma", "overlap", "expr", "n"},
		Aliases: map[string]string{"s": "sigma", "e": "expr"},
		Inputs:  avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			d := &cosineDenoiser{
				FormatFilter: pixels.NewFormatFilter(c, "bgr24 rgb24 gbrp"), size: 1 << o.Int("n", 3, 3, 4),
				threshold: float32(int(float64(float32(o.Float("sigma", 0, 0, 999))) * 3)), forward: forwardCosine8, inverse: inverseCosine8,
			}
			if d.size == 16 {
				d.forward, d.inverse = forwardCosine16, inverseCosine16
			}
			overlap := o.Int("overlap", -1, -1, 15)
			if overlap < 0 {
				overlap = d.size - 1
			}
			if d.step = d.size - overlap; d.step < 1 {
				return nil, errors.New("the option overlap must be smaller than the size of a block")
			}
			if text := o.String("expr", ""); text != "" {
				var err error
				if d.factor, err = eval.Parse(text, []string{"c"}); err != nil {
					return nil, err
				}
			}
			return d, nil
		},
	})
}

// cosineTransform is a transform of a list of values. Refer to [forwardCosine8].
type cosineTransform = func(dst, src []float32, dstStep, srcStep int)

// cosineDenoiser removes the small coefficients of the cosine transform of each block. The result is the mean value of all blocks that
// contain a pixel.
type cosineDenoiser struct {
	pixels.FormatFilter
	size, step       int              // The width of a block, and the distance between two blocks.
	threshold        float32          // The filter removes the coefficients that are smaller than this number.
	factor           *eval.Expression // Gives the factor for a coefficient, or nil to use the threshold.
	forward, inverse cosineTransform

	width, height int         // The size of the area with blocks.
	colors        []float32   // The three color planes, one after the other.
	sums          []float32   // The sums of the blocks.
	weights       []float32   // For each pixel, one divided by the number of blocks that contain it.
	spectrums     [][]float32 // For each of the last rows, the transforms of its parts that are a row of a block.
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (d *cosineDenoiser) ConfigureOutput(*avfilter.Link) error {
	in := d.Context.Inputs[0]
	if in.Width < d.size || in.Height < 2*(d.size-1) {
		return errors.New("the picture is too small for the size of a block")
	}
	d.width, d.height = in.Width-(in.Width-d.size)%d.step, in.Height-(in.Height-d.size)%d.step
	if d.width != in.Width {
		d.Context.Log("The last %d horizontal pixels won't be denoised", in.Width-d.width)
	}
	if d.height != in.Height {
		d.Context.Log("The last %d vertical pixels won't be denoised", in.Height-d.height)
	}
	d.colors, d.sums = make([]float32, 3*d.width*d.height), make([]float32, d.width*d.height)
	d.weights = make([]float32, d.width*d.height)
	columns, rows := d.countBlocks(d.width), d.countBlocks(d.height)
	for i := range d.weights {
		d.weights[i] = float32(1 / float64(columns[i%d.width]*rows[i/d.width]))
	}
	d.spectrums = make([][]float32, d.size)
	for i := range d.spectrums {
		d.spectrums[i] = make([]float32, ((d.width-d.size)/d.step+1)*d.size)
	}
	return nil
}

// countBlocks returns the number of blocks that contain each position of a row or a column.
//
// Parameters:
//   - length: the length of the row or the column.
func (d *cosineDenoiser) countBlocks(length int) []int {
	counts := make([]int, length)
	for start := 0; start+d.size <= length; start += d.step {
		for i := range d.size {
			counts[start+i]++
		}
	}
	return counts
}

// FilterFrame implements [avfilter.FrameFilter].
func (d *cosineDenoiser) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Edit(d.Context, frame, func(frame *avutil.Frame) {
		// The filter operates on the sum of the colors and on two differences, because their noise is less similar than the noise of the colors.
		// These numbers are 1/sqrt(3), 1/sqrt(2), 1/sqrt(6) and 2/sqrt(6).
		const third, half, sixth, twoSixths = 0.5773502691896258, 0.7071067811865475, 0.4082482904638631, 0.8164965809277261
		size := d.width * d.height
		sums, reds, greens := d.colors[:size], d.colors[size:][:size], d.colors[2*size:]
		each := func(f func(x, at int, row rgbRow[uint8])) {
			y := 0
			eachRGBRow(frame, func(row rgbRow[uint8]) {
				if y < d.height {
					for x := range d.width {
						f(x*row.step, y*d.width+x, row)
					}
				}
				y++
			})
		}
		each(func(x, at int, row rgbRow[uint8]) {
			r, g, b := float32(row.r[x]), float32(row.g[x]), float32(row.b[x])
			sums[at] = float32(r*third) + float32(g*third) + float32(b*third)
			reds[at] = float32(r*half) - float32(b*half)
			greens[at] = float32(r*sixth) - float32(g*twoSixths) + float32(b*sixth)
		})
		for i := range 3 {
			d.denoise(d.colors[i*size:][:size])
		}
		each(func(x, at int, row rgbRow[uint8]) {
			sum, red, green := float32(sums[at]*third), float32(reds[at]*half), float32(greens[at]*sixth)
			row.r[x] = truncate[uint8](sum+red+green, 255)
			row.g[x] = truncate[uint8](sum-float32(greens[at]*twoSixths), 255)
			row.b[x] = truncate[uint8](sum-red+green, 255)
		})
	})
}

// denoise removes the noise of a plane.
//
// Parameters:
//   - plane: the plane.
func (d *cosineDenoiser) denoise(plane []float32) {
	size, blocks := d.size, len(d.spectrums[0])/d.size
	// Adjacent blocks have most of their rows in common. Thus the function transforms each part of a row only one time.
	transformRow := func(y int) {
		for i := range blocks {
			d.forward(d.spectrums[y%size][i*size:], plane[y*d.width+i*d.step:], 1, 1)
		}
	}
	clear(d.sums)
	var part, spectrum, square [16 * 16]float32
	next := 0
	for top := 0; top+size <= d.height; top += d.step {
		for ; next < top+size; next++ {
			transformRow(next)
		}
		for i := range blocks {
			for y := range size {
				copy(part[y*size:][:size], d.spectrums[(top+y)%size][i*size:])
			}
			for x := range size {
				d.forward(spectrum[x:], part[x:], size, size)
			}
			d.reduce(spectrum[:size*size])
			clear(square[:])
			for y := range size {
				d.inverse(square[y*size:], spectrum[y*size:], 1, 1)
			}
			for x := range size {
				d.inverse(d.sums[top*d.width+i*d.step+x:], square[x:], d.width, size)
			}
		}
	}
	for i, sum := range d.sums {
		plane[i] = sum * d.weights[i]
	}
}

// reduce changes the coefficients of a block.
//
// Parameters:
//   - coefficients: the coefficients.
func (d *cosineDenoiser) reduce(coefficients []float32) {
	if d.factor != nil {
		for i, v := range coefficients {
			coefficients[i] = float32(float64(v) * d.factor.Eval([]float64{float64(max(v, -v))}))
		}
		return
	}
	// The order of positive numbers is the same for their bits. A comparison of integers does not need a jump, which is important because
	// the result is not predictable.
	const withoutSign = 1<<31 - 1
	threshold := math.Float32bits(d.threshold)
	for i, v := range coefficients {
		bits := math.Float32bits(v)
		if bits&withoutSign < threshold {
			bits = 0
		}
		coefficients[i] = math.Float32frombits(bits)
	}
}
