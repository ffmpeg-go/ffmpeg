// The filter fftdnoiz.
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

// Ported to Go from libavfilter/vf_fftdnoiz.c in FFmpeg 9.1.

package picture

import (
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
	"github.com/avsuite-go/ffmpeg/internal/window"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "fftdnoiz", Description: "Denoise frames using 3D FFT.",
		Options: []string{"sigma", "amount", "block", "overlap", "method", "prev", "next", "planes", "window"},
		Inputs:  avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.InternalTimeline,
		New: newSpectrumDenoiser,
	})
}

// spectrumDenoiser removes noise from the spectrum of small blocks. The noise is in the frequencies with little power.
type spectrumDenoiser struct {
	pixels.FormatFilter
	frameWindow
	center       int // The index of the frame to correct in the window.
	sigma, limit float32
	hard         bool // The filter decreases only the weak frequencies, all with the same factor.
	selected     int
	overlap      int // The number of values that two adjacent blocks have in common.

	transform *spectrumTransform
	mix       [2]*tx.Transform[float32] // The transform between the frames, forward and inverse.
	window    []float32                 // The factors for the values in a block.
	block     []complex32               // A block of a picture.
	spectrums [][]complex32             // The spectrum of the block for each frame of the window.
}

// newSpectrumDenoiser makes the filter.
//
// Parameters:
//   - c: the filter.
//   - o: the options.
func newSpectrumDenoiser(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	size, before, after := o.Int("block", 32, 8, 256), o.Int("prev", 0, 0, 1), o.Int("next", 0, 0, 1)
	d := &spectrumDenoiser{
		FormatFilter: pixels.NewFormatFilter(c, blurFormats), frameWindow: frameWindow{size: 1 + before + after}, center: before,
		sigma: float32(o.Float("sigma", 1, 0, 100)), limit: 1 - float32(o.Float("amount", 1, 0.01, 1)),
		hard:     o.NamedInt("method", 0, 0, 1, map[string]int{"wiener": 0, "hard": 1}) == 1,
		selected: o.Int("planes", 7, 0, 15), overlap: int(math.RoundToEven(float64(float32(size) * float32(o.Float("overlap", 0.5, 0.2, 0.8))))),
		window: make([]float32, size*size), block: make([]complex32, size*size), spectrums: make([][]complex32, 1+before+after),
	}
	shape := window.New(window.Function(o.NamedInt("window", int(window.Hann), 0, int(window.Kaiser), window.Names)), size+1)
	for i := range d.window {
		d.window[i] = shape[i/size] * shape[i%size]
	}
	for i := range d.spectrums {
		d.spectrums[i] = make([]complex32, size*size)
	}
	for inverse := range d.mix {
		var err error
		if d.mix[inverse], err = tx.New[float32](tx.FFT, d.size, inverse == 1, 1, 0); err != nil {
			return nil, err
		}
	}
	var err error
	d.transform, err = newSpectrumTransform(size)
	return d, err
}

// FilterFrame implements [avfilter.FrameFilter].
func (d *spectrumDenoiser) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	if len(d.frames) == 0 { // The first frame replaces the frame before it.
		for range d.center {
			d.add(frame.Share())
		}
	}
	if !d.add(frame) {
		return nil
	}
	frame = d.frames[d.center].Share()
	if d.Context.Disabled {
		return d.Context.Outputs[0].Push(frame)
	}
	return pixels.Draw(d.Context, frame, d.draw)
}

// RequestFrame implements [avfilter.Requester]. At the end, the last frame replaces the frame after it.
func (d *spectrumDenoiser) RequestFrame(*avfilter.Link) error {
	in := d.Context.Inputs[0]
	err := in.RequestFrame()
	if err != io.EOF || d.size-d.center == 1 || len(d.frames) == 0 {
		return err
	}
	last := d.frames[len(d.frames)-1].Share()
	defer d.Close()
	return d.FilterFrame(in, last)
}

// draw calculates a frame.
//
// Parameters:
//   - out: receives the frame.
func (d *spectrumDenoiser) draw(out *avutil.Frame) {
	depth := out.PixelFormat.Descriptor().Component[0].Depth
	planes := make([][]pixels.RowSet, len(d.frames))
	for i, frame := range d.frames {
		planes[i] = pixels.PlaneRows(frame)
	}
	step := d.transform.size - d.overlap
	for plane, dst := range pixels.PlaneRows(out) {
		if d.selected>>plane&1 == 0 {
			dst.CopyFrom(planes[d.center][plane])
			continue
		}
		for top := 0; top < dst.Height; top += step {
			for left := 0; left < dst.Width/((depth+7)/8); left += step {
				for i := range planes {
					d.load(d.spectrums[i], planes[i][plane], left, top, depth)
				}
				d.reduce(depth)
				d.store(dst, left, top, depth)
			}
		}
	}
}

// load calculates the spectrum of a block.
//
// Parameters:
//   - spectrum: receives the spectrum.
//   - src: the plane.
//   - left, top: the position of the area that the block changes. The block is larger on all sides.
//   - depth: the number of bits in a value.
func (d *spectrumDenoiser) load(spectrum []complex32, src pixels.RowSet, left, top, depth int) {
	size, margin := d.transform.size, d.overlap/2
	wide := (depth + 7) / 8
	width := src.Width/wide - left
	columns, rows := min(size, width+margin), min(size, src.Height-top+margin)
	scale := 1 / float32(len(d.frames)*size*size)
	for y := range rows {
		row, dst, factors := src.Row(reflectIndex(top+y-margin, src.Height-1))[left*wide:], d.block[y*size:][:size], d.window[y*size:][:size]
		value := func(x int) float32 { return float32(row[x]) }
		if depth > 8 {
			row := avutil.View[uint16](row)
			value = func(x int) float32 { return float32(row[x]) }
		}
		for x := range columns {
			// The values before the area are a mirror picture of the area, also if the plane continues to the left.
			dst[x] = complex32{Re: float32(value(reflectIndex(x-margin, width-1))*scale) * factors[x]}
		}
		for x := columns; x < size; x++ {
			dst[x] = dst[columns-1]
		}
	}
	d.transform.analyze(spectrum, d.block, rows)
}

// store writes the center of a block.
//
// Parameters:
//   - dst: receives the values.
//   - left, top, depth: refer to load.
func (d *spectrumDenoiser) store(dst pixels.RowSet, left, top, depth int) {
	size, margin, step, wide := d.transform.size, d.overlap/2, d.transform.size-d.overlap, (depth+7)/8
	columns, rows := min(step, dst.Width/wide-left), min(step, dst.Height-top)
	d.transform.synthesize(d.block, d.spectrums[d.center], margin, margin+rows)
	for y := range rows {
		at := (margin+y)*size + margin
		row, factors := d.block[at:][:columns], d.window[at:][:columns]
		storeIntegers(dst.Row(top + y)[left*wide:][:columns*wide], depth, func(x int) int32 { return roundToInt32(row[x].Re / factors[x]) })
	}
}

// reduce decreases the frequencies with little power.
//
// Parameters:
//   - depth: the number of bits in a value.
func (d *spectrumDenoiser) reduce(depth int) {
	level := float32(int(1) << (depth - 8))
	size := d.transform.size
	sigma := d.sigma * float32(level*level) / (float32(d.size) * float32(size) * float32(size))
	if d.size == 1 {
		for i, v := range d.spectrums[0] {
			d.spectrums[0][i] = d.weaken(v, sigma)
		}
		return
	}
	var in, out [3]complex32
	for i := range d.spectrums[0] {
		for k, spectrum := range d.spectrums {
			in[k] = spectrum[i]
		}
		d.mix[0].Complex(out[:d.size], in[:d.size], 1)
		for k := range d.spectrums {
			out[k] = d.weaken(out[k], sigma)
		}
		d.mix[1].Complex(in[:d.size], out[:d.size], 1)
		d.spectrums[d.center][i] = in[d.center]
	}
}

// weaken decreases one frequency.
//
// Parameters:
//   - v: the frequency.
//   - sigma: the power of the noise.
func (d *spectrumDenoiser) weaken(v complex32, sigma float32) complex32 {
	power, factor := float32(v.Re*v.Re)+float32(v.Im*v.Im), float32(1)
	if !d.hard {
		factor = max(d.limit, (power-sigma)/(power+1e-15))
	} else if power < sigma {
		factor = d.limit
	}
	return complex32{Re: v.Re * factor, Im: v.Im * factor}
}

// reflectIndex returns the position of the value that replaces a value outside a row. The row continues as a mirror picture, without
// a second copy of the last value.
//
// Parameters:
//   - v: the position.
//   - last: the last position in the row.
func reflectIndex(v, last int) int {
	if last == 0 {
		return 0
	}
	for v < 0 || v > last {
		if v = -v; v < 0 {
			v += 2 * last
		}
	}
	return v
}
