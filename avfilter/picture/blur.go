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

	"github.com/ffmpeg-go/ffmpeg/avfilter"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/internal/audiodsp"
	"github.com/ffmpeg-go/ffmpeg/internal/kernel"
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
const blurFormats = yuvFormats8 + "yuvj411p " + yuvFormats16 + yuvAlphaFormats16 + planarRGB + grayFormats

// planeFilter is the common part of the filters that change the selected planes of a picture.
type planeFilter struct {
	formatFilter
	selected int // The bit with the index of a plane selects it.
}

// newPlaneFilter reads the option "planes".
//
// Parameters:
//   - c: the filter.
//   - o: the options.
func newPlaneFilter(c *avfilter.Context, o *avutil.Options) planeFilter {
	return planeFilter{formatFilter{c, blurFormats}, o.Int("planes", 15, 0, 15)}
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
	return edit(b.context, frame, func(frame *avutil.Frame) {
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
	width, height := planeSize(frame, plane)
	columns, rows := b.columns[:width*height], b.rows[:width*height]
	exchange(width, height, func(y, left, right int) {
		for x, v := range planeRow[T](frame, plane, y, width)[left:right] {
			columns[(left+x)*height+y] = float32(v)
		}
	})
	b.horizontal.apply(columns, height, b.steps)
	exchange(width, height, func(y, left, right int) {
		row := rows[y*width+left : y*width+right]
		for x := range row {
			row[x] = columns[(left+x)*height+y]
		}
	})
	b.vertical.apply(rows, width, b.steps)

	scale, limit := b.horizontal.scale*b.vertical.scale, float32(int(1)<<frame.PixelFormat.Descriptor().Component[0].Depth-1)
	for y := range height {
		row := planeRow[T](frame, plane, y, width)
		for x, v := range rows[y*width:][:width] {
			row[x] = T(math.RoundToEven(float64(min(max(v*scale, 0), limit))))
		}
	}
}

// exchange calls a function for parts of the rows of a plane. The order keeps the columns that the function uses in the
// cache of the processor.
//
// Parameters:
//   - width, height: the size of the plane.
//   - f: the function. Its parameters are a row, the first column, and the column after the last one.
func exchange(width, height int, f func(y, left, right int)) {
	for top := 0; top < height; top += transposeBlock {
		for left := 0; left < width; left += transposeBlock {
			for y := top; y < min(top+transposeBlock, height); y++ {
				f(y, left, min(left+transposeBlock, width))
			}
		}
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
	return replacePicture(b.context, frame, func(out *avutil.Frame) {
		b.each(frame, func(plane int) {
			if in.PixelFormat.Descriptor().Component[0].Depth > 8 {
				blurAverage[uint16](b, out, frame, plane)
			} else {
				blurAverage[uint8](b, out, frame, plane)
			}
		})
	})
}

// replacePicture sends a new picture to the output. At the start, the new picture is a copy of the input.
//
// Parameters:
//   - c: the filter.
//   - frame: the input. The function releases it.
//   - draw: writes to the new picture.
func replacePicture(c *avfilter.Context, frame *avutil.Frame, draw func(out *avutil.Frame)) error {
	defer frame.Release()
	out := frame.Share()
	if err := out.MakeWritable(); err != nil {
		out.Release()
		return err
	}
	draw(out)
	return c.Outputs[0].Push(out)
}

// drawPicture sends a new picture to the output. At the start, the new picture has the properties of the input, but not
// its pixels.
//
// Parameters:
//   - c: the filter.
//   - frame: the input. The function releases it.
//   - draw: writes all pixels of the new picture.
func drawPicture(c *avfilter.Context, frame *avutil.Frame, draw func(out *avutil.Frame)) error {
	defer frame.Release()
	out, err := c.Outputs[0].NewVideoFrame()
	if err != nil {
		return err
	}
	out.CopyProperties(frame)
	draw(out)
	return c.Outputs[0].Push(out)
}

// blurAverage blurs one plane. It keeps the sum of each column, and it changes the sums from one row to the next.
//
// Parameters:
//   - b: the filter.
//   - out: receives the values.
//   - in: the picture.
//   - plane: the index of the plane.
func blurAverage[T uint8 | uint16](b *averageBlur, out, in *avutil.Frame, plane int) {
	width, height := planeSize(in, plane)
	row := func(y int) []T { return planeRow[T](in, plane, min(max(y, 0), height-1), width) }
	sums := make([]int, width)
	for y := -b.height - 1; y < b.height; y++ {
		for x, v := range row(y) {
			sums[x] += int(v)
		}
	}
	// This multiplication has the same result as a division by the number of values, but it is faster.
	reciprocal := math.MaxUint64/uint64((2*b.width+1)*(2*b.height+1)) + 1

	for y := range height {
		added, removed := row(y+b.height), row(y-b.height-1)
		for x := range sums {
			sums[x] += int(added[x]) - int(removed[x])
		}
		sum := (b.width + 1) * sums[0]
		for x := range b.width {
			sum += sums[min(x, width-1)]
		}
		dst := planeRow[T](out, plane, y, width)
		for x := range dst {
			sum += sums[min(x+b.width, width-1)]
			if x > 0 {
				sum -= sums[max(x-b.width-1, 0)]
			} else {
				sum -= sums[0]
			}
			mean, _ := bits.Mul64(uint64(sum), reciprocal)
			dst[x] = T(mean)
		}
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
		yuvFormats8 + "yuv420p9 yuv422p9 yuv444p9 yuv420p10 yuv422p10 yuv444p10 yuv440p10 yuv420p12 yuv422p12 yuv444p12 yuv440p12 " +
			"yuv420p16 yuv422p16 yuv444p16 yuva444p9 yuva444p10 yuva444p12 yuva444p16 yuva422p9 yuva422p10 yuva422p12 yuva422p16 " +
			"yuva420p9 yuva420p10 yuva420p16")...)})
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (u *unsharp) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	return replacePicture(u.context, frame, func(out *avutil.Frame) {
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
	width, height := planeSize(in, plane)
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
		src := planeRow[T](in, plane, min(max(y, 0), height-1), width)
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
		src, dst := planeRow[T](in, plane, y-s.y, width), planeRow[T](out, plane, y-s.y, width)
		for x, blurred := range line[:width] {
			v := int64(src[x])
			dst[x] = T(min(max(v+(v-int64((blurred+half)>>shift))*s.amount>>16, 0), limit))
		}
	}
}
