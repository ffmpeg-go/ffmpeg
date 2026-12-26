// The filter fftfilt.
// Copyright (c) 2015 Arwa Arif <arwaarif1994@gmail.com>
// Copyright (c) 2017 Paul B Mahol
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

// Ported to Go from libavfilter/vf_fftfilt.c in FFmpeg 9.1.

package picture

import (
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "fftfilt", Description: "Apply arbitrary expressions to pixels in frequency domain.",
		Options: []string{"dc_Y", "dc_U", "dc_V", "weight_Y", "weight_U", "weight_V", "eval"},
		Inputs:  avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: newFrequencyFilter,
	})
}

// frequencyFilter multiplies each frequency of a picture with the result of an expression.
type frequencyFilter struct {
	pixels.FormatFilter
	expressions [3]*eval.Expression
	gains       [3]int // The change of the mean value.
	eachFrame   bool   // The filter calculates the expressions again for each frame.
	planes      [3]frequencyPlane
}

// frequencyPlane has the frequencies of a plane. The transform of real numbers gives pairs of numbers, but the expressions and the
// transform of the columns use each number of a pair as an independent number.
type frequencyPlane struct {
	width, height int                       // The size of the transform.
	across, down  [2]*tx.Transform[float32] // The transforms of the rows and the columns, forward and inverse.
	rows          []float32                 // The transforms of the rows, one after the other.
	input         []float32                 // A row or a column before a transform.
	columns       []float32                 // The transforms of the columns, one after the other.
	weights       []float64                 // The factor for each number in columns.
}

// The variables of the expressions. The order must be the same as in frequencyNames.
const (
	frequencyX = iota
	frequencyY
	frequencyWidth
	frequencyHeight
	frequencyNumber
	frequencySizeX
	frequencySizeY
)

var frequencyNames = []string{"X", "Y", "W", "H", "N", "WS", "HS"}

// newFrequencyFilter makes the filter.
//
// Parameters:
//   - c: the filter.
//   - o: the options.
func newFrequencyFilter(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	f := &frequencyFilter{
		FormatFilter: pixels.NewFormatFilter(c, "gray gray9 gray10 gray12 gray14 gray16 yuv444p yuvj444p yuv420p yuvj420p yuv422p yuvj422p "+
			"yuv420p9 yuv420p10 yuv420p12 yuv420p14 yuv420p16 yuv422p9 yuv422p10 yuv422p12 yuv422p14 yuv422p16 "+
			"yuv444p9 yuv444p10 yuv444p12 yuv444p14 yuv444p16"),
		eachFrame: o.NamedInt("eval", 0, 0, 1, map[string]int{"init": 0, "frame": 1}) == 1,
	}
	letters, texts := [3]string{"Y", "U", "V"}, [3]string{}
	var functions []eval.Function
	for i, letter := range letters {
		f.gains[i] = o.Int("dc_"+letter, 0, 0, 1000)
		texts[i] = o.String("weight_"+letter, map[int]string{0: "1"}[i])
		functions = append(functions, eval.Function{Name: "weight_" + letter, Parameters: 2, Call: func(_ any, x, y float64) float64 {
			return f.planes[i].at(x, y)
		}})
	}
	// A chroma plane without its own settings uses the other chroma plane, or luma.
	for i, other := range [3]int{0, 2, 1} {
		if f.gains[i] == 0 {
			f.gains[i] = f.gains[other]
		}
		if texts[i] == "" {
			texts[i] = texts[other]
		}
	}
	if f.gains[1] == 0 {
		f.gains[1], f.gains[2] = f.gains[0], f.gains[0]
	}
	if texts[1] == "" {
		texts[1], texts[2] = texts[0], texts[0]
	}
	for i, text := range texts {
		var err error
		if f.expressions[i], err = eval.Parse(text, frequencyNames, functions...); err != nil {
			return nil, err
		}
	}
	return f, nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (f *frequencyFilter) ConfigureOutput(*avfilter.Link) error {
	in := f.Context.Inputs[0]
	d := in.PixelFormat.Descriptor()
	for i := range d.Planes() {
		p := &f.planes[i]
		width, height := d.PlaneWidth(i, in.Width), d.PlaneHeight(i, in.Height)
		p.width, p.height = 1<<bits.Len(uint(width)), 1<<bits.Len(uint(height))
		for inverse := range 2 {
			var err error
			if p.across[inverse], err = tx.New[float32](tx.RDFT, p.width, inverse == 1, 1, 0); err != nil {
				return err
			}
			if p.down[inverse], err = tx.New[float32](tx.RDFT, p.height, inverse == 1, 1, 0); err != nil {
				return err
			}
		}
		p.rows, p.columns = make([]float32, height*(p.width+2)), make([]float32, p.width*(p.height+2))
		p.input = make([]float32, max(p.width, p.height)+2)
		p.weights = make([]float64, p.width*p.height)
		if !f.eachFrame {
			f.evaluate(i, 0)
		}
	}
	return nil
}

// evaluate calculates the factors for a plane.
//
// Parameters:
//   - plane: the index of the plane.
//   - number: the number of the frame.
func (f *frequencyFilter) evaluate(plane, number int) {
	in, p := f.Context.Inputs[0], &f.planes[plane]
	d := in.PixelFormat.Descriptor()
	values := make([]float64, len(frequencyNames))
	values[frequencyNumber] = float64(number)
	values[frequencyWidth], values[frequencyHeight] = float64(d.PlaneWidth(plane, in.Width)), float64(d.PlaneHeight(plane, in.Height))
	values[frequencySizeX], values[frequencySizeY] = float64(p.width), float64(p.height)
	for i := range p.weights {
		values[frequencyX], values[frequencyY] = float64(i/p.height), float64(i%p.height)
		p.weights[i] = f.expressions[plane].Eval(values)
	}
}

// at returns the number of a frequency for the expressions.
//
// Parameters:
//   - x, y: the position. If it is outside the transform, the function starts again at the other side.
func (p *frequencyPlane) at(x, y float64) float64 {
	if p.columns == nil {
		return 0
	}
	return float64(p.columns[int(pixels.ToInt32(x))&(p.width-1)*(p.height+2)+int(pixels.ToInt32(y))&(p.height-1)])
}

// FilterFrame implements [avfilter.FrameFilter].
func (f *frequencyFilter) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Draw(f.Context, frame, func(out *avutil.Frame) {
		depth := frame.PixelFormat.Descriptor().Component[0].Depth
		sources, results := pixels.PlaneRows(frame), pixels.PlaneRows(out)
		for i, src := range sources {
			f.planes[i].analyze(src, depth)
		}
		if f.eachFrame {
			for i := range sources {
				f.evaluate(i, int(in.FramesOut))
			}
		}
		for i, dst := range results {
			p := &f.planes[i]
			for x := range p.width {
				column, weights := p.columns[x*(p.height+2):][:p.height], p.weights[x*p.height:][:p.height]
				for y, weight := range weights {
					column[y] = float32(float64(column[y]) * weight)
				}
			}
			p.columns[0] += float32(p.width * p.height * f.gains[i] << (depth - 8))
			p.synthesize(dst, depth)
		}
	})
}

// extendWithMirror fills the end of a transform. The first half of the new values continues the end of the row, and the second half
// continues its start, because the transform repeats the row.
//
// Parameters:
//   - values: the input of the transform.
//   - size: the number of values that the row has.
func extendWithMirror(values []float32, size int) {
	middle := size + (len(values)-size)/2
	for i := size; i < middle; i++ {
		values[i] = values[2*size-i-1]
	}
	for i := middle; i < len(values); i++ {
		values[i] = values[len(values)-i]
	}
}

// analyze calculates the frequencies.
//
// Parameters:
//   - src: the plane.
//   - depth: the number of bits in a value.
func (p *frequencyPlane) analyze(src pixels.RowSet, depth int) {
	width := src.Width / ((depth + 7) / 8)
	stride := p.width + 2
	for y := range src.Height {
		row := p.input[:p.width]
		loadFloats(row[:width], src.Row(y), depth)
		extendWithMirror(row, width)
		p.across[0].Real(p.rows[y*stride:][:stride], row, 1)
	}
	for x := range p.width {
		column := p.input[:p.height]
		for y := range src.Height {
			column[y] = p.rows[y*stride+x]
		}
		extendWithMirror(column, src.Height)
		p.down[0].Real(p.columns[x*(p.height+2):][:p.height+2], column, 1)
	}
}

// synthesize calculates the values of a plane from the frequencies. It changes the frequencies.
//
// Parameters:
//   - dst: receives the plane.
//   - depth: the number of bits in a value.
func (p *frequencyPlane) synthesize(dst pixels.RowSet, depth int) {
	stride := p.width + 2
	for x := range p.width {
		column := p.input[:p.height]
		p.down[1].Real(column, p.columns[x*(p.height+2):][:p.height+2], 1)
		for y := range dst.Height {
			p.rows[y*stride+x] = column[y]
		}
	}
	scale := 1 / float32(p.width*p.height)
	for y := range dst.Height {
		row, frequencies := p.input[:p.width], p.rows[y*stride:][:stride]
		frequencies[p.width] = 0 // As in FFmpeg, the result does not have the highest frequency.
		p.across[1].Real(row, frequencies, 1)
		storeIntegers(dst.Row(y), depth, func(x int) int32 { return roundToInt32(row[x] * scale) })
	}
}

// roundToInt32 returns the nearest integer. If two integers are equally near, the result is the even one.
//
// Parameters:
//   - v: the number.
func roundToInt32(v float32) int32 { return int32(int64(math.RoundToEven(float64(v)))) }
