// Pictures and samples of the VP9 decoder
// Copyright (C) 2013 Ronald S. Bultje <rsbultje gmail com>
// Copyright (C) 2013 Clément Bœsch <u pkh me>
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

// Ported to Go from libavcodec/vp9.c and vp9recon.c in FFmpeg 9.1.

package vp9

import (
	"unsafe"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// sample is the type of one value in a picture: uint8 for a depth of 8 bits, and uint16 for the other depths.
type sample interface{ ~uint8 | ~uint16 }

// area is a rectangle of samples in a plane or in a temporary buffer.
type area[P sample] struct {
	pix    []P // The samples, from the first one of the rectangle.
	stride int // The distance between two rows.
}

// limit changes a number to the nearest value that is possible for a sample.
//
// Parameters:
//   - v: the number.
//   - most: the largest value of a sample.
func limit[P sample](v, most int32) P { return P(min(max(v, 0), most)) }

// samples has the values of three planes. Only one of the lists contains data.
type samples struct {
	bytes [3][]uint8
	words [3][]uint16 // For depths of more than 8 bits.
}

// samplesOf returns the planes with a specified type.
//
// Parameters:
//   - s: the samples. Their depth must agree with the type.
func samplesOf[P sample](s *samples) *[3][]P {
	if unsafe.Sizeof(P(0)) == 1 {
		return (*[3][]P)(unsafe.Pointer(&s.bytes))
	}
	return (*[3][]P)(unsafe.Pointer(&s.words))
}

// format has the properties of the samples and the size of a picture.
type format struct {
	pixels         avutil.PixelFormat
	depth          int
	smallX, smallY bool // The planes for chroma have half of the samples in this direction.
	width, height  int
}

// units returns the numbers of units with 4 samples in 8 samples of luma, for the two directions.
//
// Parameters:
//   - plane: the plane.
func (f *format) units(plane int) (across, down int) {
	across, down = 2, 2
	if plane > 0 && f.smallX {
		across = 1
	}
	if plane > 0 && f.smallY {
		down = 1
	}
	return across, down
}

// planeSize returns the size of a plane in samples.
//
// Parameters:
//   - plane: the plane.
func (f *format) planeSize(plane int) (width, height int) {
	across, down := f.units(plane)
	return (f.width*across + 1) / 2, (f.height*down + 1) / 2
}

// picture is a decoded frame. The decoder uses its memory again when no field of the decoder refers to it.
type picture struct {
	format
	samples
	buffer   *avutil.Buffer
	strides  [3]int       // In samples.
	motion   []motion     // For each unit of 8x8 samples.
	segments []uint8      // For each unit of 8x8 samples.
	frame    avutil.Frame // The properties for the user.
}

// squares returns the number of squares with 64x64 samples in each direction.
func (f *format) squares() (columns, rows int) { return (f.width + 63) / 64, (f.height + 63) / 64 }

// newSamples makes three planes.
//
// Parameters:
//   - f: the format.
//   - columns: the number of squares in a row.
//   - rows: the number of rows of luma.
//   - allocate: returns the memory. Its parameter is the number of bytes.
func newSamples(f *format, columns, rows int, allocate func(size int) []byte) (s samples, data [3][]byte, strides [3]int) {
	size := 1
	if f.depth > 8 {
		size = 2
	}
	var lengths [3]int
	total := 0
	for plane := range lengths {
		across, down := f.units(plane)
		strides[plane] = 32 * across * columns
		lengths[plane] = strides[plane] * max(rows*down/2, 1) * size
		total += lengths[plane]
	}
	all := allocate(total)
	for plane, length := range lengths {
		data[plane], all = all[:length:length], all[length:]
		if size == 1 {
			s.bytes[plane] = data[plane]
		} else {
			s.words[plane] = unsafe.Slice((*uint16)(unsafe.Pointer(&data[plane][0])), length/2)
		}
	}
	return s, data, strides
}

// allocate gives the picture the memory for a format. The picture must not have a buffer.
//
// Parameters:
//   - f: the format.
func (p *picture) allocate(f format) {
	columns, rows := f.squares()
	p.format = f
	var data [3][]byte
	p.samples, data, p.strides = newSamples(&f, columns, 64*rows, func(size int) []byte {
		p.buffer = avutil.NewBuffer(size)
		return p.buffer.Data
	})
	p.motion = cleared(p.motion, 64*columns*rows)
	p.segments = cleared(p.segments, 64*columns*rows)
	size := 1
	if f.depth > 8 {
		size = 2
	}
	p.frame = avutil.Frame{PixelFormat: f.pixels, Width: f.width, Height: f.height}
	for plane, stride := range p.strides {
		p.frame.Linesize[plane] = stride * size
	}
	p.frame.Data = data[:]
}

// cleared returns a list that contains zeros. It uses the memory of a different list if that is large enough.
//
// Parameters:
//   - list: the other list.
//   - size: the number of elements.
func cleared[T comparable](list []T, size int) []T {
	if cap(list) < size {
		return make([]T, size)
	}
	list = list[:size]
	clear(list)
	return list
}

// painter makes the samples of the blocks. There is one type for each size of a sample. Each tile has its own painter.
type painter interface {
	// paintIntra makes the samples of the current block from adjacent samples.
	paintIntra(t *tile)
	// paintInter makes the samples of the current block from other frames.
	paintInter(t *tile)
	// keepLine keeps the last row of samples before the loop filter changes it.
	keepLine(t *tile, row int)
	// deblock applies the loop filter to a square with 64x64 samples.
	deblock(w *work, row, column int)
}

// newPainter returns the functions for a depth.
//
// Parameters:
//   - depth: the number of bits in a sample.
func newPainter(depth int) painter {
	if depth > 8 {
		return &samplePainter[uint16]{most: 1<<uint(depth) - 1, kernels: plainKernels[uint16, int64]()}
	}
	return &samplePainter[uint8]{most: 255, kernels: byteKernels.Best}
}

// samplePainter is the implementation of [painter].
type samplePainter[P sample] struct {
	most int32 // The largest value of a sample.
	kernels[P]

	edge    edge[P]
	outside [outsideStride * outsideRows]P // A block that is partly outside a reference.
	middle  [64 * outsideRows]P            // The result of the horizontal filter.
}

// paintIntra implements [painter].
func (p *samplePainter[P]) paintIntra(t *tile) {
	b := &t.block
	for plane := range 3 {
		p.eachTransform(t, plane, func(at transformPlace, n int, dst area[P], pix []P, start int) {
			mode := int(b.chromaMode)
			if plane == 0 {
				mode = int(b.mode(at.x, at.y))
			}
			p.readEdge(t, at, pix, start, dst.stride)
			p.predict(dst, mode)
			if !b.skip {
				p.addResidue(t, at, n, dst)
			}
		})
	}
}

// paintInter implements [painter].
func (p *samplePainter[P]) paintInter(t *tile) {
	b := &t.block
	for _, reference := range b.references[:1+number(b.compound)] {
		if t.sources[reference].invalid {
			t.invalidReference = true
			for plane := range t.coefficients {
				clear(t.coefficients[plane][:])
			}
			return
		}
	}
	p.predictMotion(t)
	if b.skip {
		return
	}
	for plane := range 3 {
		p.eachTransform(t, plane, func(at transformPlace, n int, dst area[P], _ []P, _ int) { p.addResidue(t, at, n, dst) })
	}
}

// eachTransform calls a function for each transform block in the visible part of the current block.
//
// Parameters:
//   - t: the tile.
//   - plane: the plane.
//   - paint: the function. Its parameters are the position, the index of the first coefficient divided by 16, the samples, all
//     samples of the plane and the position in the plane.
func (p *samplePainter[P]) eachTransform(t *tile, plane int, paint func(at transformPlace, n int, dst area[P], pix []P, start int)) {
	b := &t.block
	pix, stride := samplesOf[P](&t.picture.samples)[plane], t.picture.strides[plane]
	across, down := t.units(plane)
	first := 4*down*b.row*stride + 4*across*b.column
	width, height := t.visibleArea(plane)
	size := b.transformSize(plane)
	step := 1 << uint(size)
	n := 0
	for y := 0; y < height; y += step {
		for x := 0; x < width; x += step {
			start := first + 4*y*stride + 4*x
			paint(transformPlace{plane, x, y, size}, n, area[P]{pix[start:], stride}, pix, start)
			n += step * step
		}
	}
}

// addResidue adds the coefficients of a transform block to its prediction.
//
// Parameters:
//   - t: the tile.
//   - at: the position of the transform block.
//   - n: the index of the first coefficient, divided by 16.
//   - dst: the samples.
func (p *samplePainter[P]) addResidue(t *tile, at transformPlace, n int, dst area[P]) {
	count := t.ends[at.plane][n]
	if count == 0 {
		return
	}
	block := t.coefficients[at.plane][16*n:]
	kind := cosineCosine
	if at.plane == 0 {
		kind = t.kind(at.x, at.y, t.header.lossless)
	}
	switch {
	case t.header.lossless:
		p.addWalsh(dst, block, at.size, kind, extent{}, p.most)
	case count == 1 && kind == cosineCosine:
		p.addMean(dst, block, at.size, p.most)
	default:
		p.addTransform(dst, block, at.size, kind, scanOrders[at.size][kind].extents[count], p.most)
	}
}

// keepLine implements [painter].
func (p *samplePainter[P]) keepLine(t *tile, row int) {
	lines, planes := samplesOf[P](t.lines), samplesOf[P](&t.picture.samples)
	for plane, line := range lines {
		across, down := t.units(plane)
		stride := t.picture.strides[plane]
		first, last := 4*across*t.start, 4*across*t.end
		copy(line[first:last], planes[plane][(4*down*(row+8)-1)*stride+first:])
	}
}
