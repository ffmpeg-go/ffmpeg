// the scaler
// Copyright (C) 2001-2012 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libswscale/swscale.c and libswscale/slice.c in FFmpeg 9.1.

package swscale

import "github.com/avsuite-go/ffmpeg/avutil"

// step converts a picture. A conversion can have more than one step, with a picture between each two of them.
type step interface {
	// start prepares the step for a new source picture.
	start(src *picture)
	// run writes the rows from y to y+height-1 of the output. Different workers can run at the same time.
	run(worker int, dst, src *picture, y, height int)
	// alignment returns the number that divides the first row of each part.
	alignment() int
	// serial tells if one worker must write all rows in their order.
	serial() bool
}

// geometry describes the positions in one direction for luma and for chroma.
type geometry struct {
	luma, chroma         *filterBank
	lumaStep, chromaStep int // The distance in the input for one output sample, multiplied by 65536.
}

// scalerSetup contains the decisions that a [scaler] needs.
type scalerSetup struct {
	src, dst               format
	srcWidth, srcHeight    int
	dstWidth, dstHeight    int
	chromaSrcWidth         int
	chromaDstWidth         int
	srcShiftX, srcShiftY   int // The base-2 logarithm of the chroma subsampling.
	dstShiftX, dstShiftY   int
	srcBits, dstBits       int
	horizontal, vertical   geometry
	fast                   bool // Use the fast bilinear algorithm for the horizontal scaling.
	alpha                  bool
	fullChroma             bool
	dither                 Dither
	clearErrors            bool // Do not use the dither errors of the previous picture.
	lumaRange, chromaRange *rangeChange
	toYUV                  *rgbToYUV
	toRGB                  *yuvToRGB
}

// scaler changes the size of a picture and its format. It first scales the rows that an output row needs, and
// then calculates the output row from them.
//
// S is the type of the input samples and T is the type of the samples in the scaled rows.
type scaler[S sample, T line] struct {
	scalerSetup
	reader      reader[S]
	writer      writer[T]
	chroma      bool // The source and the output have colors.
	chromaLine  []T  // The chroma without colors.
	workers     []*scalerWorker[S, T]
	deep        bool
	scaleLuma   func(dst []T, src []S)
	scaleChroma func(dst []T, src []S)
}

// scalerWorker is the memory of one worker.
type scalerWorker[S sample, T line] struct {
	scratch    *scratch
	input      [2][]S
	y, u, v, a *lineBuffer[T]
}

// lineBuffer keeps the last scaled rows.
type lineBuffer[T line] struct {
	lines  [][]T
	tags   []int // The index of the source row in each line.
	window [][]T
}

// linePadding is the number of samples after the end of a scaled row. They have the value of the center, because
// some output formats write more pixels than the width.
const linePadding = 16

// newLineBuffer allocates the memory.
//
// Parameters:
//   - count: the number of rows.
//   - width: the number of samples in a row.
func newLineBuffer[T line](count, width int) *lineBuffer[T] {
	b := &lineBuffer[T]{make([][]T, count), make([]int, count), make([][]T, count)}
	for i := range b.lines {
		b.lines[i] = neutralLine[T](width)
		b.tags[i] = -1
	}
	return b
}

// neutralLine makes a row with the value of the center.
//
// Parameters:
//   - width: the number of samples.
func neutralLine[T line](width int) []T {
	row := make([]T, width+linePadding)
	for i := range row {
		row[i] = T((lineLimit[T]() + 1) / 2)
	}
	return row
}

// clear forgets all rows.
func (b *lineBuffer[T]) clear() {
	for i := range b.tags {
		b.tags[i] = -1
	}
}

// slot returns the memory for a source row, and tells if it already contains the row.
//
// Parameters:
//   - y: the index of the source row.
func (b *lineBuffer[T]) slot(y int) (row []T, ready bool) {
	i := y % len(b.lines)
	ready = b.tags[i] == y
	b.tags[i] = y
	return b.lines[i], ready
}

// rows returns the rows from y.
//
// Parameters:
//   - y: the first source row.
func (b *lineBuffer[T]) rows(y int) [][]T {
	for i := range b.window {
		b.window[i] = b.lines[(y+i)%len(b.lines)]
	}
	return b.window
}

// newScaler makes a scaler.
//
// Parameters:
//   - s: the decisions.
//   - workers: the number of workers.
func newScaler[S sample, T line](s scalerSetup, workers int) *scaler[S, T] {
	c := &scaler[S, T]{scalerSetup: s, deep: s.src.is9To14Bit() || s.src.is16Bit()}
	c.reader = newReader[S](s.src, s.toYUV, s.srcShiftX == 1, s.srcShiftY)
	c.writer = newWriter[T](s.dst, s.toRGB, s.fullChroma, s.dither)
	c.chroma = !s.src.isGray() && !s.src.isMono() && !s.dst.isGray()
	c.chromaLine = neutralLine[T](max(s.dstWidth, s.chromaDstWidth))
	shift := lineShift(s.src, s.srcBits, isWide[T]())
	scale := lineScaler[S, T]()
	c.scaleLuma = func(dst []T, src []S) { scale(dst, src, s.horizontal.luma, shift) }
	c.scaleChroma = func(dst []T, src []S) { scale(dst, src, s.horizontal.chroma, shift) }
	if s.fast {
		c.scaleLuma = func(dst []T, src []S) { fastLuma(dst, src, s.horizontal.lumaStep) }
		c.scaleChroma = func(dst []T, src []S) { fastChroma(dst, src, s.horizontal.chromaStep) }
	}
	for range workers {
		w := &scalerWorker[S, T]{scratch: newScratch(s.dstWidth)}
		for i := range w.input {
			w.input[i] = make([]S, s.srcWidth)
		}
		w.y = newLineBuffer[T](s.vertical.luma.size, s.dstWidth)
		if c.chroma {
			w.u = newLineBuffer[T](s.vertical.chroma.size, s.chromaDstWidth)
			w.v = newLineBuffer[T](s.vertical.chroma.size, s.chromaDstWidth)
		}
		if s.alpha {
			w.a = newLineBuffer[T](s.vertical.luma.size, s.dstWidth)
		}
		c.workers = append(c.workers, w)
	}
	return c
}

func (c *scaler[S, T]) alignment() int { return 1 << c.dstShiftY }
func (c *scaler[S, T]) serial() bool {
	return c.dither == DitherErrorDiffusion && (c.dst.isMono() || c.dst.isRGB() && c.dst.BitsPerPixel() <= 8)
}

func (c *scaler[S, T]) start(src *picture) {
	if p, ok := c.reader.(interface{ prepare(*picture) }); ok {
		p.prepare(src)
	}
	if c.clearErrors {
		c.workers[0].scratch.clearErrors()
	}
}

func (c *scaler[S, T]) run(worker int, dst, src *picture, y, height int) {
	w := c.workers[worker]
	r := rows[T]{deep: c.deep}
	if !c.chroma {
		r.u = make([][]T, c.vertical.chroma.size)
		for i := range r.u {
			r.u[i] = c.chromaLine
		}
		r.v = r.u
	} else {
		w.u.clear()
		w.v.clear()
	}
	w.y.clear()
	for end := y + height; y < end; y++ {
		r.index = y
		first := int(c.vertical.luma.positions[y])
		r.luma = c.vertical.luma.at(y)
		for i := first; i < first+len(r.luma); i++ {
			c.scaleLumaRow(w, src, i)
		}
		r.y = w.y.rows(first)
		if c.alpha {
			r.a = w.a.rows(first)
		}
		chromaY := y >> c.dstShiftY
		first = int(c.vertical.chroma.positions[chromaY])
		r.chroma = c.vertical.chroma.at(chromaY)
		if c.chroma {
			for i := first; i < first+len(r.chroma); i++ {
				c.scaleChromaRow(w, src, i)
			}
			r.u, r.v = w.u.rows(first), w.v.rows(first)
		}
		c.writer.write(dst, &r, w.scratch)
	}
}

// scaleLumaRow reads a source row and changes the width of luma and alpha.
//
// Parameters:
//   - w: the worker.
//   - src: the source.
//   - y: the index of the row.
func (c *scaler[S, T]) scaleLumaRow(w *scalerWorker[S, T], src *picture, y int) {
	row, ready := w.y.slot(y)
	if ready {
		return
	}
	row = row[:c.dstWidth]
	c.scaleLuma(row, c.reader.luma(src, y, w.input[0]))
	applyRange(c.lumaRange, row)
	if c.alpha {
		row, _ = w.a.slot(y)
		c.scaleLuma(row[:c.dstWidth], c.reader.alpha(src, y, w.input[0]))
	}
}

// scaleChromaRow reads a chroma row and changes its width.
//
// Parameters: refer to [scaler.scaleLumaRow].
func (c *scaler[S, T]) scaleChromaRow(w *scalerWorker[S, T], src *picture, y int) {
	rowU, ready := w.u.slot(y)
	if ready {
		return
	}
	rowV, _ := w.v.slot(y)
	rowU, rowV = rowU[:c.chromaDstWidth], rowV[:c.chromaDstWidth]
	u, v := c.reader.chroma(src, y, w.input[0][:c.chromaSrcWidth], w.input[1][:c.chromaSrcWidth])
	c.scaleChroma(rowU, u)
	c.scaleChroma(rowV, v)
	applyRange(c.chromaRange, rowU)
	applyRange(c.chromaRange, rowV)
}

// simpleStep is the base of steps that have no state. The function convert does all the work.
type simpleStep struct {
	align   int
	convert func(dst, src *picture, y, height int)
}

func (s *simpleStep) start(*picture) {}
func (s *simpleStep) alignment() int { return max(s.align, 1) }
func (s *simpleStep) serial() bool   { return false }
func (s *simpleStep) run(_ int, dst, src *picture, y, height int) {
	s.convert(dst, src, y, height)
}

// rowStep makes a step that converts each row of a packed format.
//
// Parameters:
//   - convert: the function for one row.
func rowStep(convert func(dst, src []byte, width int)) step {
	return &simpleStep{convert: func(dst, src *picture, y, height int) {
		for i := y; i < y+height; i++ {
			convert(dst.row(0, i), src.row(0, i), dst.width)
		}
	}}
}

// opaqueStep copies a picture and sets the unused bytes, so that the picture is opaque.
//
// Parameters:
//   - offset: the position of the unused byte in a pixel.
func opaqueStep(offset int) step {
	return rowStep(func(dst, src []byte, width int) {
		copy(dst, src[:4*width])
		for i := range width {
			dst[4*i+offset] = 255
		}
	})
}

// xyzStep converts XYZ to RGB, or the opposite.
//
// Parameters:
//   - t: the conversion.
//   - big: true if the words are big-endian.
func xyzStep(t *xyzTransform, big bool) step {
	return rowStep(func(dst, src []byte, width int) { t.convert(dst, src, width, big) })
}

// gammaStep changes the colors of an RGBA64LE picture with a power function.
//
// Parameters:
//   - power: the power.
func gammaStep(power float64) step {
	table := gammaTable(65536, power, 65535, func(v float64) float64 { return v })
	return rowStep(func(dst, src []byte, width int) {
		copy(dst, src[:8*width])
		for i := range width {
			for c := range 3 {
				at := 8*i + 2*c
				putWord(dst[at:], table[word(src[at:], false)], false)
			}
		}
	})
}

// newScalerStep selects the types of the scaler.
//
// Parameters:
//   - s: the decisions.
//   - workers: the number of workers.
func newScalerStep(s scalerSetup, workers int) step {
	switch bytes, wide := s.srcBits == 8, s.dstBits > 14; {
	case bytes && wide:
		return newScaler[uint8, int32](s, workers)
	case bytes:
		return newScaler[uint8, int16](s, workers)
	case wide:
		return newScaler[uint16, int32](s, workers)
	}
	return newScaler[uint16, int16](s, workers)
}

// newPicture allocates a picture.
//
// Parameters:
//   - f: the format.
//   - width, height: the size.
func newPicture(f avutil.PixelFormat, width, height int) (*picture, error) {
	p := &picture{format: describe(f), width: width, height: height}
	sizes, err := avutil.ImageLinesizes(f, width)
	if err != nil {
		return nil, err
	}
	for i := range sizes {
		sizes[i] = (sizes[i] + 63) &^ 63
	}
	p.stride = sizes
	for i, size := range avutil.ImagePlaneSizes(f, height, sizes) {
		p.data[i] = make([]byte, size+64)
	}
	return p, nil
}
