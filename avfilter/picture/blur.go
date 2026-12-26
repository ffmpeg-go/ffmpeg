// filters that blur or sharpen a picture
// Copyright (c) 2016 Paul B Mahol
// Copyright (c) 2011 Pascal Getreuer
// Copyright (c) 2002 Remi Guyomarch <rguyom@pobox.com>
// Copyright (c) 2010 Daniel G. Taylor <dan@programmer-art.org>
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

// Ported to Go from libavfilter/vf_gblur.c, libavfilter/vf_avgblur.c and libavfilter/vf_unsharp.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"math"
	"math/bits"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "gblur", Description: "Apply Gaussian Blur filter.", Options: []string{"sigma", "steps", "planes", "sigmaV"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			sigma, steps := o.Float("sigma", 0.5, 0, 1024), o.Int("steps", 1, 1, 6)
			b := &gaussianBlur{planeFilter: newPlaneFilter(c, o), steps: steps}
			vertical := o.Float("sigmaV", -1, -1, 1024)
			if vertical < 0 {
				vertical = sigma
			}
			b.horizontal, b.vertical = newDecay(float32(sigma), steps), newDecay(float32(vertical), steps)
			return b, nil
		},
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "avgblur", Description: "Apply Average Blur filter.", Options: []string{"sizeX", "planes", "sizeY"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			b := &averageBlur{planeFilter: newPlaneFilter(c, o), width: o.Int("sizeX", 1, 1, 1024), height: o.Int("sizeY", 0, 0, 1024)}
			if b.height == 0 {
				b.height = b.width
			}
			return b, nil
		},
	})
	options, aliases := []string{}, map[string]string{}
	for _, plane := range []string{"luma", "chroma", "alpha"} {
		options = append(options, plane+"_msize_x", plane+"_msize_y", plane+"_amount")
		aliases[plane[:1]+"x"], aliases[plane[:1]+"y"] = plane+"_msize_x", plane+"_msize_y"
		aliases[plane[:1]+"a"] = plane + "_amount"
	}
	avfilter.Register(&avfilter.Descriptor{
		Name: "unsharp", Description: "Sharpen or blur the input video.", Options: options, Aliases: aliases,
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			u := &unsharp{context: c}
			for i, plane := range []string{"luma", "chroma", "alpha"} {
				amount := 0.0
				if i == 0 {
					amount = 1
				}
				width, height := o.Int(plane+"_msize_x", 5, 3, 23), o.Int(plane+"_msize_y", 5, 3, 23)
				if width&height&1 == 0 {
					return nil, errors.New("the size of the matrix must be odd")
				}
				m := sharpening{x: width / 2, y: height / 2, amount: int64(float64(float32(o.Float(plane+"_amount", amount, -2, 5))) * 65536)}
				if m.shift() > 25 {
					return nil, errors.New("the matrix is too large")
				}
				u.matrices[i] = m
			}
			return u, nil
		},
	})
}

// blurFormats are the names of the formats that the filters gblur and avgblur support.
const blurFormats = pixels.YUVFormats8 + "yuvj411p " + pixels.YUVFormats16 + pixels.YUVAlphaFormats16 + planarRGB + pixels.GrayFormats

// withoutFormats removes names from a list of formats.
//
// Parameters:
//   - formats: the list.
//   - removed: the names.
func withoutFormats(formats string, removed ...string) string {
	return strings.Join(slices.DeleteFunc(strings.Fields(formats), func(name string) bool { return slices.Contains(removed, name) }), " ")
}

// planeFilter is the common part of the filters that change the selected planes of a picture.
type planeFilter struct {
	pixels.FormatFilter
	selected int // The bit with the index of a plane selects it.
}

// newPlaneFilter reads the option "planes".
//
// Parameters:
//   - c: the filter.
//   - o: the options.
func newPlaneFilter(c *avfilter.Context, o *avutil.Options) planeFilter {
	return planeFilter{pixels.NewFormatFilter(c, blurFormats), o.Int("planes", 15, 0, 15)}
}

// each calls a function for each selected plane.
//
// Parameters:
//   - frame: the picture.
//   - f: the function.
func (p *planeFilter) each(frame *avutil.Frame, f func(plane int)) {
	for i := range frame.PixelFormat.Descriptor().Planes() {
		if p.selected>>i&1 != 0 {
			f(i)
		}
	}
}

// gaussianBlur is a blur with a Gaussian function. It adds a part of each value to the next value, in the two directions.
// The time does not depend on the size of the blur.
type gaussianBlur struct {
	planeFilter
	steps                int
	horizontal, vertical decay
	columns, rows        []float32 // The values of a plane. In columns, the values of a column are one after the other.
}

// decay has the factors for one direction.
type decay struct {
	factor float32 // The part of a value that the filter adds to the next value.
	edge   float32 // The factor for the first and the last value. It replaces the values out of the picture.
	scale  float32 // The factor for the result.
}

// newDecay calculates the factors.
//
// Parameters:
//   - sigma: the standard deviation of the Gaussian function.
//   - steps: how often the program uses the filter.
func newDecay(sigma float32, steps int) decay {
	lambda := float64(sigma*sigma) / (2 * float64(steps))
	factor := (1 + float64(2*lambda) - math.Sqrt(1+float64(4*lambda))) / (2 * lambda)
	normal := func(v float64, replacement float32) float32 {
		if f := float32(v); f >= 0x1p-126 && f <= math.MaxFloat32 {
			return f
		}
		return replacement
	}
	return decay{normal(factor, 0), normal(1/(1-factor), 1), normal(math.Pow(factor/lambda, float64(steps)), 1)}
}

// apply filters all columns of a plane.
//
// Parameters:
//   - values: the plane.
//   - width: the number of values in a row.
//   - steps: refer to [newDecay].
func (d decay) apply(values []float32, width, steps int) {
	last := len(values) - width
	for range steps {
		audiodsp.Scale.Best(values[:width], values[:width], d.edge)
		for i := width; i <= last; i += width {
			audiodsp.MulAddFused.Best(values[i:i+width], values[i-width:i], d.factor)
		}
		audiodsp.Scale.Best(values[last:], values[last:], d.edge)
		for i := last; i > 0; i -= width {
			audiodsp.MulAddFused.Best(values[i-width:i], values[i:i+width], d.factor)
		}
	}
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (b *gaussianBlur) ConfigureInput(in *avfilter.Link) error {
	b.columns, b.rows = make([]float32, in.Width*in.Height), make([]float32, in.Width*in.Height)
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (b *gaussianBlur) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Edit(b.Context, frame, func(frame *avutil.Frame) {
		b.each(frame, func(plane int) {
			if in.PixelFormat.Descriptor().Component[0].Depth > 8 {
				blurGaussian[uint16](b, frame, plane)
			} else {
				blurGaussian[uint8](b, frame, plane)
			}
		})
	})
}

// blurGaussian blurs one plane. The horizontal filter operates on a plane with exchanged rows and columns. Thus the two
// directions use the same function, which processes many values at the same time.
//
// Parameters:
//   - b: the filter.
//   - frame: the picture.
//   - plane: the index of the plane.
func blurGaussian[T uint8 | uint16](b *gaussianBlur, frame *avutil.Frame, plane int) {
	width, height := pixels.PlaneSize(frame, plane)
	columns, rows := b.columns[:width*height], b.rows[:width*height]
	limit := float32(int(1)<<frame.PixelFormat.Descriptor().Component[0].Depth - 1)
	for y := range height {
		toFloats(rows[y*width:][:width], pixels.PlaneRow[T](frame, plane, y, width), 1)
	}
	across, down := splitRows(rows, width), splitRows(columns, height)
	transposeRows(down, across, transposeLongs.Best)
	b.horizontal.apply(columns, height, b.steps)
	transposeRows(across, down, transposeLongs.Best)
	b.vertical.apply(rows, width, b.steps)

	roundFloats.Best(rows, b.horizontal.scale*b.vertical.scale, limit)
	for y := range height {
		toIntegers(pixels.PlaneRow[T](frame, plane, y, width), rows[y*width:][:width], limit, 1)
	}
}

// splitRows returns the rows of a plane as groups of 32 bits.
//
// Parameters:
//   - values: the plane.
//   - width: the number of values in a row.
func splitRows(values []float32, width int) [][]uint32 {
	return slices.Collect(slices.Chunk(avutil.View[uint32](avutil.Bytes(values)), width))
}

// roundFloats has the versions of [roundFloatsPlain].
var roundFloats = kernel.New(roundFloatsPlain)

// roundFloatsPlain multiplies numbers by a factor and rounds the products to integers.
//
// Parameters:
//   - values: the numbers. The function replaces them.
//   - factor: the factor.
//   - limit: the largest result. The smallest result is 0.
func roundFloatsPlain(values []float32, factor, limit float32) {
	for i, v := range values {
		values[i] = float32(math.RoundToEven(float64(min(max(v*factor, 0), limit))))
	}
}

// averageBlur replaces each value with the mean value of a rectangle.
type averageBlur struct {
	planeFilter
	width, height int // The distance from the center to the edges of the rectangle.
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (b *averageBlur) ConfigureInput(in *avfilter.Link) error {
	d := in.PixelFormat.Descriptor()
	b.width = min(b.width, (in.Width+1<<d.ChromaShiftX-1)>>d.ChromaShiftX/2)
	b.height = min(b.height, (in.Height+1<<d.ChromaShiftY-1)>>d.ChromaShiftY/2)
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (b *averageBlur) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Replace(b.Context, frame, func(out *avutil.Frame) {
		b.each(frame, func(plane int) {
			if in.PixelFormat.Descriptor().Component[0].Depth > 8 {
				blurAverage(b, out, frame, plane, averageWords)
			} else {
				blurAverage(b, out, frame, plane, averageBytes)
			}
		})
	})
}

// averageKernels has the functions of the filter for one type of values. They have versions with vectors.
type averageKernels[T uint8 | uint16] struct {
	move *kernel.Table[func(sums []uint32, added, removed []T)]
	mean *kernel.Table[func(dst []T, first, last []uint64, count int)]
}

var (
	averageBytes = averageKernels[uint8]{kernel.New(moveSums[uint8]), kernel.New(meanOfSpans[uint8])}
	averageWords = averageKernels[uint16]{kernel.New(moveSums[uint16]), kernel.New(meanOfSpans[uint16])}
)

// moveSums moves the sums of the columns down by one row.
//
// Parameters:
//   - sums: the sum for each column.
//   - added, removed: the row after the last one, and the first row. They have the length of sums.
func moveSums[T uint8 | uint16](sums []uint32, added, removed []T) {
	added, removed = added[:len(sums)], removed[:len(sums)]
	for x := range sums {
		sums[x] += uint32(added[x]) - uint32(removed[x])
	}
}

// meanOfSpans calculates mean values from running totals.
//
// Parameters:
//   - dst: receives the mean values.
//   - first, last: the totals before and after the values of each span. They have the length of dst.
//   - count: the number of values for a mean value.
func meanOfSpans[T uint8 | uint16](dst []T, first, last []uint64, count int) {
	first, last = first[:len(dst)], last[:len(dst)]
	if count == 1 {
		for x := range dst {
			dst[x] = T(last[x] - first[x])
		}
		return
	}
	// This multiplication has the same result as a division by the number of values, but it is faster.
	reciprocal := math.MaxUint64/uint64(count) + 1
	for x := range dst {
		mean, _ := bits.Mul64(last[x]-first[x], reciprocal)
		dst[x] = T(mean)
	}
}

// blurAverage blurs one plane. It keeps the sum of each column, and it changes the sums from one row to the next.
//
// Parameters:
//   - b: the filter.
//   - out: receives the values.
//   - in: the picture.
//   - plane: the index of the plane.
//   - kernels: the functions for the type of the values.
func blurAverage[T uint8 | uint16](b *averageBlur, out, in *avutil.Frame, plane int, kernels averageKernels[T]) {
	width, height := pixels.PlaneSize(in, plane)
	row := func(y int) []T { return pixels.PlaneRow[T](in, plane, min(max(y, 0), height-1), width) }
	sums, none := make([]uint32, width), make([]T, width)
	for y := -b.height - 1; y < b.height; y++ {
		kernels.move.Best(sums, row(y), none)
	}
	size := 2*b.width + 1
	totals := make([]uint64, width+size) // The running totals of the sums. The edge columns repeat out of the picture.
	for y := range height {
		kernels.move.Best(sums, row(y+b.height), row(y-b.height-1))
		total, at := uint64(0), totals[1:]
		for x := range b.width {
			total += uint64(sums[0])
			at[x] = total
		}
		at = at[b.width:]
		for x, v := range sums {
			total += uint64(v)
			at[x] = total
		}
		at = at[width:]
		for x := range at {
			total += uint64(sums[width-1])
			at[x] = total
		}
		kernels.mean.Best(pixels.PlaneRow[T](out, plane, y, width), totals, totals[size:], size*(2*b.height+1))
	}
}

// unsharp adds the difference between a picture and its blurred copy to the picture.
type unsharp struct {
	context  *avfilter.Context
	matrices [3]sharpening // For luma, chroma and alpha.
}

// sharpening has the options for a plane.
type sharpening struct {
	x, y   int   // The distance from the center to the edges of the matrix.
	amount int64 // The factor for the difference, with 16 bits after the point.
}

// shift returns the number of bits to remove from the sum of all values in the matrix.
func (s sharpening) shift() int { return 2 * (s.x + s.y) }

// Negotiate implements [avfilter.Negotiator].
func (u *unsharp) Negotiate() error {
	u.context.SetCommon(avfilter.Formats{PixelFormats: avfilter.NewList(avfilter.PixelFormatsByName(
		pixels.YUVFormats8 + "yuv420p9 yuv422p9 yuv444p9 yuv420p10 yuv422p10 yuv444p10 yuv440p10 yuv420p12 yuv422p12 yuv444p12 yuv440p12 " +
			"yuv420p16 yuv422p16 yuv444p16 yuva444p9 yuva444p10 yuva444p12 yuva444p16 yuva422p9 yuva422p10 yuva422p12 yuva422p16 " +
			"yuva420p9 yuva420p10 yuva420p16")...)})
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (u *unsharp) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Replace(u.context, frame, func(out *avutil.Frame) {
		for plane := range in.PixelFormat.Descriptor().Planes() {
			s := u.matrices[[4]int{0, 1, 1, 2}[plane]]
			if s.amount == 0 {
				continue
			}
			if in.PixelFormat.Descriptor().Component[0].Depth > 8 {
				sharpen[uint16](s, out, frame, plane)
			} else {
				sharpen[uint8](s, out, frame, plane)
			}
		}
	})
}

// addWords is the function that adds two rows of numbers.
var addWords = kernel.New(addWordsPlain)

// addWordsPlain adds two rows of numbers.
//
// Parameters:
//   - dst: receives the sums. It can be the same memory as a.
//   - a, b: the numbers. The length must be the same as the length of dst.
func addWordsPlain(dst, a, b []uint32) {
	a, b = a[:len(dst)], b[:len(dst)]
	for i := range dst {
		dst[i] = a[i] + b[i]
	}
}

// sharpen changes one plane. The factors in the matrix are binomial coefficients. Thus the sum of each value and the next
// value, two times for each unit of the distance, gives the blurred picture.
//
// Parameters:
//   - s: the options.
//   - out: receives the values.
//   - in: the picture.
//   - plane: the index of the plane.
func sharpen[T uint8 | uint16](s sharpening, out, in *avutil.Frame, plane int) {
	width, height := pixels.PlaneSize(in, plane)
	limit := int64(1)<<in.PixelFormat.Descriptor().Component[0].Depth - 1
	size := width + 2*s.x
	memory := make([]uint32, (2*s.y+1)*size)
	line := memory[:size]
	sums := make([][]uint32, 2*s.y) // The rows from before, with a different number of additions.
	for i := range sums {
		sums[i] = memory[(i+1)*size:][:size]
	}
	shift, half := s.shift(), uint32(1)<<(s.shift()-1)

	for y := -s.y; y < height+s.y; y++ {
		src := pixels.PlaneRow[T](in, plane, min(max(y, 0), height-1), width)
		for x := range s.x {
			line[x], line[s.x+width+x] = uint32(src[0]), uint32(src[width-1])
		}
		for x, v := range src {
			line[s.x+x] = uint32(v)
		}
		for n := size - 1; n >= width; n-- {
			addWords.Best(line[:n], line[:n], line[1:n+1])
		}
		for i, sum := range sums {
			addWords.Best(sum[:width], sum[:width], line[:width])
			sums[i], line = line, sum
		}
		if y < s.y {
			continue
		}
		src, dst := pixels.PlaneRow[T](in, plane, y-s.y, width), pixels.PlaneRow[T](out, plane, y-s.y, width)
		for x, blurred := range line[:width] {
			v := int64(src[x])
			dst[x] = T(min(max(v+(v-int64((blurred+half)>>shift))*s.amount>>16, 0), limit))
		}
	}
}
