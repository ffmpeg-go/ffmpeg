// The filter bm3d.
// Copyright (c) 2015-2016 mawen1250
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

// Ported to Go from libavfilter/vf_bm3d.c in FFmpeg 9.1.
//
// Permission is hereby granted, free of charge, to any person obtaining a copy
// of this software and associated documentation files (the "Software"), to deal
// in the Software without restriction, including without limitation the rights
// to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
// copies of the Software, and to permit persons to whom the Software is
// furnished to do so, subject to the following conditions:
//
// The above copyright notice and this permission notice shall be included in all
// copies or substantial portions of the Software.
//
// THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
// IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
// FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
// AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
// LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
// OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
// SOFTWARE.

package picture

import (
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "bm3d", Description: "Block-Matching 3D denoiser.", Timeline: avfilter.InternalTimeline, Outputs: avfilter.VideoPads,
		Options: []string{"sigma", "block", "bstep", "group", "range", "mstep", "thmse", "hdthr", "estim", "ref", "planes"},
		New:     newBlockDenoiser,
	})
}

// blockDenoiser removes noise. For each block, it finds similar blocks in the same picture. Then it calculates the cosine transform
// of the group in three dimensions, makes the small coefficients smaller, and transforms the group back. Each pixel of the result is
// a weighted mean value from all groups that contain it.
type blockDenoiser struct {
	planeCombiner
	sigma     float32 // The strength of the noise.
	size      int     // The width and the height of a block.
	step      int     // The distance between two blocks.
	count     int     // The maximum number of blocks in a group.
	reach     int     // The maximum distance to a similar block.
	matchStep int     // The distance between two blocks in the search.
	maxError  float32 // The maximum mean square error of a similar block.
	threshold float32 // The factor for the limit below which a coefficient becomes zero.
	wiener    bool    // Uses the coefficients of the second picture to calculate the factor for each coefficient.

	block, group     cosinePair
	first, second    blockGroup // The groups from the two pictures.
	matches          []blockMatch
	sums, weights    []float32 // For each pixel, the sum of the weighted results, and the sum of the weights.
	row, in, out     []float32
	plane, transpose []float32
}

// blockMatch is a block that is similar to the current one.
type blockMatch struct {
	error float64
	x, y  int
}

// blockGroup has the blocks of a group. For each position in a block, the values of all blocks are adjacent.
type blockGroup struct {
	values []float32
}

// cosinePair is a cosine transform and its inverse.
type cosinePair struct {
	forward, inverse *tx.Transform[float32]
}

// newCosinePair returns the transforms for a length.
//
// Parameters:
//   - n: the length.
func newCosinePair(n int) (p cosinePair, err error) {
	if p.forward, err = tx.New[float32](tx.DCT, n, false, 1, 0); err == nil {
		p.inverse, err = tx.New[float32](tx.DCT, n/2, true, float64(float32(.5)/float32(n)), 0)
	}
	return p, err
}

// newBlockDenoiser returns the filter bm3d.
//
// Parameters:
//   - c: the context of the filter.
//   - o: the options.
func newBlockDenoiser(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	d := &blockDenoiser{
		sigma: float32(o.Float("sigma", 1, 0, 99999.9)), size: o.Int("block", 16, 8, 64), step: o.Int("bstep", 4, 1, 64),
		count: o.Int("group", 1, 1, 256), reach: o.Int("range", 9, 1, math.MaxInt32), matchStep: o.Int("mstep", 1, 1, 64),
		maxError: float32(o.Float("thmse", 0, 0, math.MaxInt32)), threshold: float32(o.Float("hdthr", 2.7, 0, math.MaxInt32)),
		wiener: o.NamedInt("estim", 0, 0, 1, map[string]int{"basic": 0, "final": 1}) == 1,
	}
	reference := o.Bool("ref", false)
	if d.wiener && !reference {
		c.Log("The final estimate must have a second video with the reference.")
		reference = true
	}
	if d.maxError == 0 {
		d.maxError = 400 + float32(d.sigma*80)
		if d.wiener {
			d.maxError = 200 + float32(d.sigma*10)
		}
	}
	limit := func(name string, value *int, largest int) {
		if *value > largest {
			c.Log("The option %s cannot be larger than %d.", name, largest)
			*value = largest
		}
	}
	limit("bstep", &d.step, d.size)
	limit("mstep", &d.matchStep, d.reach)
	pads := []avfilter.Pad{{Name: "source", Type: avutil.MediaVideo}, {Name: "reference", Type: avutil.MediaVideo}}
	if !reference {
		pads = pads[:1]
	}
	c.SetInputs(pads)
	d.planeCombiner = planeCombiner{
		FormatFilter: pixels.NewFormatFilter(c, blurFormats), planes: o.Int("planes", 7, 0, 15), whole: d.denoise,
		options: avfilter.SyncOptions{RepeatLast: true},
	}
	n, g := d.size, d.count
	var err error
	if d.block, err = newCosinePair(n); err != nil {
		return nil, err
	}
	if g > 1 {
		if d.group, err = newCosinePair(g); err != nil {
			return nil, err
		}
	}
	// A transform needs space for two more numbers.
	d.row, d.in, d.out = make([]float32, n), make([]float32, max(n, g)+2), make([]float32, max(n, g)+2)
	d.plane, d.transpose = make([]float32, n*n), make([]float32, n*n)
	d.first.values, d.second.values = make([]float32, n*n*g), make([]float32, n*n*g)
	d.matches = make([]blockMatch, 0, g+1)
	return d, nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (d *blockDenoiser) ConfigureOutput(out *avfilter.Link) error {
	in := d.Context.Inputs[0]
	format := in.PixelFormat.Descriptor()
	for plane := range format.Planes() {
		if width, height := format.PlaneWidth(plane, in.Width), format.PlaneHeight(plane, in.Height); d.planes>>plane&1 == 1 && min(width, height) < d.size {
			return fmt.Errorf("the plane %d is smaller than a block", plane)
		}
	}
	d.sums, d.weights = make([]float32, in.Width*in.Height), make([]float32, in.Width*in.Height)
	return d.planeCombiner.ConfigureOutput(out)
}

// denoise removes the noise from a plane.
//
// Parameters:
//   - dst: receives the plane.
//   - inputs: the plane, and optionally the plane of the second picture.
//   - depth: the number of bits in a value.
func (d *blockDenoiser) denoise(dst pixels.RowSet, inputs []pixels.RowSet, depth int) {
	src, reference := inputs[0], inputs[len(inputs)-1]
	width := src.Width / ((depth + 7) / 8)
	sums, weights := d.sums[:width*src.Height], d.weights[:width*src.Height]
	clear(sums)
	clear(weights)
	right, bottom := width-d.size, src.Height-d.size
	for top := 0; top < bottom+d.step; top += d.step {
		top = min(top, bottom)
		for left := 0; left < right+d.step; left += d.step {
			left = min(left, right)
			d.match(reference, left, top, right, bottom, depth)
			d.load(&d.first, src, depth)
			var weight float32
			if d.wiener {
				d.load(&d.second, reference, depth)
				weight = d.scaleCoefficients()
			} else {
				weight = d.removeCoefficients(depth)
			}
			d.store(width, weight)
		}
	}
	for y := range dst.Height {
		sums, weights := sums[y*width:][:width], weights[y*width:][:width]
		storeIntegers(dst.Row(y), depth, func(x int) int32 { return int32(math.RoundToEven(float64(sums[x] / weights[x]))) })
	}
}

// match finds the blocks that are similar to a block. The first one is the block itself.
//
// Parameters:
//   - src: the plane.
//   - left, top: the position of the block.
//   - right, bottom: the largest position of a block.
//   - depth: the number of bits in a value.
func (d *blockDenoiser) match(src pixels.RowSet, left, top, right, bottom, depth int) {
	d.matches = append(d.matches[:0], blockMatch{0, left, top})
	if d.count == 1 || d.maxError <= 0 {
		return
	}
	limit := float64(int(1)<<depth - 1)
	scale := float64(float64(float64(d.count)*float64(d.size)*float64(d.size)*float64(d.reach)*float64(d.reach)) / float64(limit*limit))
	largest, factor := float64(float64(d.maxError)*scale), 1/scale
	// before and after return the first and the last position of the search in one dimension.
	before := func(position int) int { return position - min(d.reach, position)/d.matchStep*d.matchStep }
	after := func(position, last int) int {
		return position + min(d.reach, last-position)/d.matchStep*d.matchStep
	}
	bytes := (depth + 7) / 8
	block := src.Data[top*src.Stride+left*bytes:]
	for y := before(top); y <= after(top, bottom); y += d.matchStep {
		for x := before(left); x <= after(left, right); x += d.matchStep {
			if x == left && y == top {
				continue
			}
			candidate, difference := src.Data[y*src.Stride+x*bytes:], uint64(0)
			// Another block cannot be better if a part of its rows already has a difference that is too large.
			for row := 0; row < d.size && float64(difference) <= largest; row++ {
				difference += pixels.SumSquares(block[row*src.Stride:][:d.size*bytes], candidate[row*src.Stride:][:d.size*bytes], depth)
			}
			if difference != 0 && float64(difference) <= largest {
				d.insert(blockMatch{float64(float64(difference) * factor), x, y})
				if len(d.matches) == d.count {
					largest = min(largest, d.matches[d.count-1].error/factor)
				}
			}
		}
	}
}

// insert adds a block to the list, which has the best block first. If the list is full, the function removes the worst block.
//
// Parameters:
//   - m: the block.
func (d *blockDenoiser) insert(m blockMatch) {
	if len(d.matches) == d.count {
		if m.error >= d.matches[d.count-1].error {
			return
		}
		d.matches = d.matches[:d.count-1]
	}
	i := len(d.matches)
	d.matches = append(d.matches, m)
	for ; i > 0 && d.matches[i-1].error > m.error; i-- {
		d.matches[i] = d.matches[i-1]
	}
	d.matches[i] = m
}

// load reads the blocks of a group and calculates their coefficients. If the group is not full, the last values of its memory have an
// effect on the result, as in FFmpeg.
//
// Parameters:
//   - g: receives the coefficients.
//   - src: the plane.
//   - depth: the number of bits in a value.
func (d *blockDenoiser) load(g *blockGroup, src pixels.RowSet, depth int) {
	n, bytes := d.size, (depth+7)/8
	for k, m := range d.matches {
		for y := range n {
			loadFloats(d.in[:n], src.Data[(m.y+y)*src.Stride+m.x*bytes:][:n*bytes], depth)
			d.block.forward.Real(d.out, d.in, 1)
			for x, v := range d.out[:n] {
				d.transpose[x*n+y] = v
			}
		}
		for y := range n {
			copy(d.in, d.transpose[y*n:][:n])
			d.block.forward.Real(d.out, d.in, 1)
			for x, v := range d.out[:n] {
				g.values[(y*n+x)*d.count+k] = v
			}
		}
	}
	d.transformGroup(g, d.group.forward)
}

// transformGroup calculates a transform for each position in a block.
//
// Parameters:
//   - g: the group.
//   - transform: the transform.
func (d *blockDenoiser) transformGroup(g *blockGroup, transform *tx.Transform[float32]) {
	if d.count == 1 {
		return
	}
	for i := 0; i < len(g.values); i += d.count {
		values := g.values[i:][:d.count]
		copy(d.in, values)
		transform.Real(d.out, d.in, 1)
		copy(values, d.out)
	}
}

// store transforms a group back and adds its blocks to the result.
//
// Parameters:
//   - width: the number of values in a row.
//   - weight: the weight of the group.
func (d *blockDenoiser) store(width int, weight float32) {
	d.transformGroup(&d.first, d.group.inverse)
	n := d.size
	for k, m := range d.matches {
		for y := range n {
			for x := range n {
				d.in[x] = d.first.values[(y*n+x)*d.count+k]
			}
			d.block.inverse.Real(d.out, d.in, 1)
			for x, v := range d.out[:n] {
				d.transpose[x*n+y] = v
			}
		}
		for y := range n {
			copy(d.in, d.transpose[y*n:][:n])
			d.block.inverse.Real(d.out, d.in, 1)
			start := (m.y+y)*width + m.x
			sums, weights := d.sums[start:][:n], d.weights[start:][:n]
			for x, v := range d.out[:n] {
				sums[x] += float32(v * weight)
				weights[x] += weight
			}
		}
	}
}

// removeCoefficients changes the small coefficients of the group to zero. It returns the weight of the group.
//
// Parameters:
//   - depth: the number of bits in a value.
func (d *blockDenoiser) removeCoefficients(depth int) float32 {
	size := float64(d.size)
	base := float32(float64(float64(float32(d.threshold*d.sigma))*math.Sqrt2*4*size*size*float64(int(1)<<(depth-8))) / 255)
	// The first coefficient of each dimension has a larger scale.
	limits := [4]float32{base, float32(base * float32(math.Sqrt2)), float32(base * 2), float32(base * float32(2*math.Sqrt2))}
	kept := 0
	for i := 0; i < len(d.first.values); i += d.count {
		position, zeros := i/d.count, 0
		if position < d.size {
			zeros++
		}
		if position%d.size == 0 {
			zeros++
		}
		values := d.first.values[i:][:len(d.matches)]
		for k, v := range values {
			limit := limits[zeros]
			if k == 0 {
				limit = limits[zeros+1]
			}
			if v > limit || v < -limit {
				kept++
			} else {
				values[k] = 0
			}
		}
	}
	return 1 / float32(max(kept, 1))
}

// scaleCoefficients multiplies each coefficient by a factor that is small if the coefficient of the second group is small. It returns
// the weight of the group.
func (d *blockDenoiser) scaleCoefficients() float32 {
	noise, sum := float32(d.sigma*d.sigma), float32(0)
	for i := 0; i < len(d.first.values); i += d.count {
		values, guides := d.first.values[i:][:len(d.matches)], d.second.values[i:][:len(d.matches)]
		for k, guide := range guides {
			power := float32(guide * guide)
			factor := power / (power + noise)
			if factor != factor { // Not a number, because the two parts are zero.
				factor = 1
			}
			values[k] = float32(values[k] * factor)
			sum += float32(factor * factor)
		}
	}
	return 1 / max(sum, 1e-15)
}
