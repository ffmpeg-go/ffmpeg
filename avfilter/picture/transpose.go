// filter that exchanges the rows and the columns of a picture
// Copyright (c) 2010 Stefano Sabatini
// Copyright (c) 2008 Vitor Sessak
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

// Ported to Go from libavfilter/vf_transpose.c in FFmpeg 9.1.

package picture

import (
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "transpose", Description: "Transpose input video.", Options: []string{"dir", "passthrough"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			direction := o.NamedInt("dir", 0, 0, 7, map[string]int{"cclock_flip": 0, "clock": 1, "cclock": 2, "clock_flip": 3})
			t := &transpose{
				context: c, reverseInput: direction&1 != 0, reverseOutput: direction&2 != 0,
				keep: avutil.Choice(o, "passthrough", keepNone, map[string]orientation{
					"none": keepNone, "landscape": keepLandscape, "portrait": keepPortrait,
				}),
			}
			if direction&4 != 0 {
				t.keep = keepLandscape
			}
			return t, nil
		},
	})
}

// orientation selects the pictures that do not change.
type orientation int

const (
	keepNone orientation = iota
	keepLandscape
	keepPortrait
)

// transpose makes the rows of the input the columns of the output.
type transpose struct {
	context       *avfilter.Context
	reverseInput  bool // The first column is the last row of the input.
	reverseOutput bool // The first row is the last row of the output.
	keep          orientation
	unchanged     bool // The filter sends the input to the output.
}

// Negotiate implements [avfilter.Negotiator].
func (t *transpose) Negotiate() error {
	t.context.SetCommon(avfilter.Formats{PixelFormats: avfilter.AnyPixelFormat(func(d *avutil.PixelDescriptor) bool {
		return d.Flags&(avutil.PixelPalette|avutil.PixelHardware|avutil.PixelBitstream) == 0 && d.ChromaShiftX == d.ChromaShiftY
	})})
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (t *transpose) ConfigureOutput(out *avfilter.Link) error {
	in := t.context.Inputs[0]
	t.unchanged = in.Width >= in.Height && t.keep == keepLandscape || in.Width <= in.Height && t.keep == keepPortrait
	if t.unchanged {
		return nil
	}
	out.Width, out.Height = in.Height, in.Width
	if in.SampleAspect.Num != 0 {
		out.SampleAspect = in.SampleAspect.Inverse()
	}
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (t *transpose) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	out := t.context.Outputs[0]
	if t.unchanged {
		return out.Push(frame)
	}
	defer frame.Release()
	result, err := out.NewVideoFrame()
	if err != nil {
		return err
	}
	result.CopyProperties(frame)
	if frame.SampleAspect.Num != 0 {
		result.SampleAspect = frame.SampleAspect.Inverse()
	}
	d := in.PixelFormat.Descriptor()
	steps := d.PixelSteps()
	for p := range d.Planes() {
		// The two directions have the same chroma subsampling.
		dst := view{result.Data[p], result.Linesize[p], d.PlaneHeight(p, out.Width), d.PlaneHeight(p, out.Height)}
		src := view{frame.Data[p], frame.Linesize[p], dst.height, dst.width}
		if t.reverseInput {
			src = src.upsideDown()
		}
		if t.reverseOutput {
			dst = dst.upsideDown()
		}
		transposePlane(dst, src, steps[p])
	}
	return out.Push(result)
}

// view is a plane of a picture. The stride can be negative. Then the data starts with the last row.
type view struct {
	data          []byte
	stride        int
	width, height int // In pixels.
}

// upsideDown returns the plane with the rows in the opposite order.
func (v view) upsideDown() view {
	v.stride = -v.stride
	return v
}

// row returns the start of a row.
//
// Parameters:
//   - y: the index of the row.
func (v view) row(y int) []byte {
	if v.stride < 0 {
		return v.data[(y+1-v.height)*v.stride:]
	}
	return v.data[y*v.stride:]
}

// transposeBlock is the size of the squares that the filter transposes. The rows of a square stay in the cache of the
// processor.
const transposeBlock = 16

// transposePlane exchanges the rows and the columns of a plane.
//
// Parameters:
//   - dst, src: the planes. The width of src is the height of dst.
//   - step: the number of bytes in a pixel.
func transposePlane(dst, src view, step int) {
	switch step {
	case 1:
		transposeValues(dst, src, transposeBytes.Best)
	case 2:
		transposeValues(dst, src, transposeWords.Best)
	case 4:
		transposeValues(dst, src, transposeLongs.Best)
	case 8:
		transposeValues(dst, src, transposeSquare[uint64])
	default:
		transposePixels(dst, src, step)
	}
}

// transposeValues exchanges the rows and the columns of a plane.
//
// Parameters:
//   - dst, src: the planes. The width of src is the height of dst.
//   - f: the function for a square.
func transposeValues[T uint8 | uint16 | uint32 | uint64](dst, src view, f squareFunc[T]) {
	transposeRows(rowsOf[T](dst), rowsOf[T](src), f)
}

// rowsOf returns the rows of a plane.
//
// Parameters:
//   - v: the plane.
func rowsOf[T uint8 | uint16 | uint32 | uint64](v view) [][]T {
	rows := make([][]T, v.height)
	for y := range rows {
		rows[y] = avutil.View[T](v.row(y))[:v.width]
	}
	return rows
}

// transposeRows exchanges the rows and the columns of a plane.
//
// Parameters:
//   - dst, src: the rows. The width of src is the number of rows in dst.
//   - f: the function for a square.
func transposeRows[T any](dst, src [][]T, f squareFunc[T]) {
	for top := 0; top < len(dst); top += transposeBlock {
		for left := 0; left < len(src); left += transposeBlock {
			f(dst, src, left, top, min(transposeBlock, len(src)-left), min(transposeBlock, len(dst)-top))
		}
	}
}

// squareFunc transposes a part of a plane. The part has a maximum of [transposeBlock] rows and columns.
//
// Parameters:
//   - dst, src: the rows of the planes.
//   - left, top: the position in dst.
//   - width, height: the size of the part in dst.
type squareFunc[T any] func(dst, src [][]T, left, top, width, height int)

// These functions have versions with vectors.
var (
	transposeBytes = kernel.New[squareFunc[uint8]](transposeSquare[uint8])
	transposeWords = kernel.New[squareFunc[uint16]](transposeSquare[uint16])
	transposeLongs = kernel.New[squareFunc[uint32]](transposeSquare[uint32])
)

// transposeSquare is a [squareFunc] for all types.
//
// Parameters: refer to squareFunc.
func transposeSquare[T any](dst, src [][]T, left, top, width, height int) {
	for x, row := range src[left : left+width] {
		for y, v := range row[top : top+height] {
			dst[top+y][left+x] = v
		}
	}
}

// transposePixels is [transposeValues] for pixels with a different size.
//
// Parameters:
//   - dst, src: the planes.
//   - size: the number of bytes in a pixel.
func transposePixels(dst, src view, size int) {
	for top := 0; top < src.height; top += transposeBlock {
		count := min(transposeBlock, src.height-top)
		for i := range count {
			line := src.row(top + i)[:src.width*size]
			for y := range dst.height {
				copy(dst.row(y)[(top+i)*size:][:size], line[y*size:])
			}
		}
	}
}
