// The calculation of the picture from the coefficients of JPEG 2000
// Copyright (c) 2007 Kamil Nowosad
// Copyright (c) 2013 Nicolas Bertrand <nicoinattendu@gmail.com>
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

// Ported to Go from libavcodec/jpeg2000dec.c and libavcodec/jpeg2000dsp.c in FFmpeg 9.1.

package jpeg2000

import (
	"math"
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

const (
	groupRows    = 16 // The rows that one goroutine processes at a time.
	groupColumns = 32
)

// A blockTask is a code block that needs its coefficients.
type blockTask struct {
	component *component
	band      *band
	block     *codeBlock
	wavelet   uint8
	shift     int // The additional bits of a region of interest in the first component.
}

// A levelTask is a component that needs one more step of the wavelet transform.
type levelTask struct {
	component *component
	wavelet   uint8
	area      area // The area after the step.
	from, to  int  // The rows or columns.
}

// A rowTask is a group of rows in a component of a tile.
type rowTask struct {
	tile     *tile
	index    int // The component.
	from, to int
}

// blockDecoders keeps the memory of the decoders for code blocks.
var blockDecoders = sync.Pool{New: func() any { return new(blockDecoder) }}

// decodeTiles calculates all samples of the picture. Each step uses all goroutines for the parts of all tiles.
//
// Parameters:
//   - f: the picture.
func (d *decoder) decodeTiles(f *avutil.Frame) {
	d.floats.reset()
	d.values.reset()
	var blocks []blockTask
	for i := range d.tiles {
		blocks = d.prepare(&d.tiles[i], blocks)
	}
	d.threads.Each(len(blocks), func(i int) {
		b := blockDecoders.Get().(*blockDecoder)
		b.decodeTask(&blocks[i])
		blockDecoders.Put(b)
	})
	d.transform()
	d.mixColors()
	d.store(f)
}

// prepare gives memory to the components of a tile and finds the code blocks that have data.
//
// Parameters:
//   - t: the tile.
//   - blocks: the blocks of the tiles before it.
//
// The result is blocks with the blocks of the tile.
func (d *decoder) prepare(t *tile, blocks []blockTask) []blockTask {
	const mostPlanes = 31
	first := len(blocks)
	for i := range t.components {
		p, c := &t.components[i], &t.codings[i]
		for j := range p.levels[:c.shown] {
			for k := range p.levels[j].bands {
				b := &p.levels[j].bands[k]
				if b.isEmpty() {
					continue
				}
				if b.planes > mostPlanes {
					t.isFailed = true
					return blocks[:first]
				}
				for l := range b.precincts {
					for m := range b.precincts[l].blocks {
						block := &b.precincts[l].blocks[m]
						// Blocks without data do not start the wavelet transform.
						if block.style&styleFast != 0 && block.passes == 0 || block.style&styleFast == 0 && block.length == 0 {
							continue
						}
						p.isCoded = true
						blocks = append(blocks, blockTask{p, b, block, c.wavelet, t.components[0].shift})
					}
				}
			}
		}
	}
	for i := range t.components {
		p := &t.components[i]
		if size := p.width() * p.height(); t.codings[i].wavelet == waveletFloat {
			p.floats = d.floats.next(size)
		} else {
			p.values = d.values.next(size)
		}
	}
	return blocks
}

// decodeTask decodes a code block and multiplies the coefficients by the quantization step.
//
// Parameters:
//   - t: the block.
func (d *blockDecoder) decodeTask(t *blockTask) {
	if t.block.style&styleFast != 0 {
		d.decodeFast(t.block, t.band.planes, t.component.shift)
	} else {
		d.decode(t.block, t.band.position, t.band.planes, t.component.shift, t.shift)
	}
	const fixedShift, preShift = 8, 6
	width, stride := t.block.width, t.component.width()
	shift := 31 - t.band.planes
	step := t.band.step / float32(uint64(1)<<shift)
	fixedStep := int64(math.MinInt32)
	if v := float64(step*(1<<preShift)*(1<<(16+fixedShift))) + 0.5; v < 1<<31 {
		fixedStep = int64(v)
	}
	integerStep := int64(t.band.step * (1 << 15))
	for y := range t.block.height {
		src := d.coefficients[y*width:][:width]
		at := (t.block.y+y)*stride + t.block.x
		switch t.wavelet {
		case waveletFloat:
			scaleFloat.Best(t.component.floats[at:][:width], src, step)
		case waveletFixed:
			dst := t.component.values[at:][:width]
			for x, c := range src {
				v := (int64(signed(c)) + 1<<(preShift-1)) >> preShift * fixedStep
				if v <= 0 {
					v-- // Halves go away from zero.
				}
				dst[x] = int32((v + 1<<15) >> 16)
			}
		default:
			dst := t.component.values[at:][:width]
			for x, c := range src {
				dst[x] = signed(c&signBit | c&^signBit>>min(shift, 31))
			}
			if integerStep != 1<<15 {
				for x, v := range dst {
					dst[x] = int32(int64(v) * integerStep / (1 << 16))
				}
			}
		}
	}
}

// signed returns the usual form of a coefficient. Refer to [blockDecoder].
//
// Parameters:
//   - v: the coefficient.
func signed(v uint32) int32 {
	mask := int32(v) >> 31
	return (int32(v&^signBit) ^ mask) - mask
}

// scaleFloat multiplies coefficients by a quantization step.
var scaleFloat = kernel.New(scaleFloatPlain)

// scaleFloatPlain multiplies coefficients by a quantization step.
//
// Parameters:
//   - dst: the result.
//   - src: the coefficients. Refer to [blockDecoder].
//   - step: the step.
func scaleFloatPlain(dst []float32, src []uint32, step float32) {
	dst = dst[:len(src)]
	for i, v := range src {
		dst[i] = float32(signed(v)) * step
	}
}

// transform does the inverse wavelet transform of all components.
func (d *decoder) transform() {
	floats, integers, fixed := floatWavelet(), integerWavelet(), fixedWavelet()
	for step := 1; step < mostLevels; step++ {
		var rows, columns []levelTask
		tallest := 0
		for i := range d.tiles {
			t := &d.tiles[i]
			for j := range t.components {
				p, c := &t.components[j], &t.codings[j]
				if t.isFailed || !p.isCoded || step >= c.shown {
					continue
				}
				task := levelTask{component: p, wavelet: c.wavelet, area: p.levels[step].area}
				tallest = max(tallest, task.area.height())
				rows = task.split(rows, task.area.height(), groupRows)
				columns = task.split(columns, task.area.width(), groupColumns)
			}
		}
		if len(rows) == 0 {
			break
		}
		d.threads.Each(len(rows), func(i int) {
			switch t := &rows[i]; t.wavelet {
			case waveletFloat:
				floats.transformRows(plane[float32]{t.component.floats, t.component.width()}, t.area, t.from, t.to)
			case waveletInteger:
				integers.transformRows(plane[int32]{t.component.values, t.component.width()}, t.area, t.from, t.to)
			default:
				fixed.transformRows(plane[int32]{t.component.values, t.component.width()}, t.area, t.from, t.to)
			}
		})
		floatScratch := sync.Pool{New: func() any { return make([]float32, tallest*groupColumns) }}
		scratch := sync.Pool{New: func() any { return make([]int32, tallest*groupColumns) }}
		d.threads.Each(len(columns), func(i int) {
			t := &columns[i]
			if t.wavelet == waveletFloat {
				s := floatScratch.Get().([]float32)
				floats.transformColumns(plane[float32]{t.component.floats, t.component.width()}, t.area, t.from, t.to, s)
				floatScratch.Put(s)
				return
			}
			w := integers
			if t.wavelet == waveletFixed {
				w = fixed
			}
			s := scratch.Get().([]int32)
			w.transformColumns(plane[int32]{t.component.values, t.component.width()}, t.area, t.from, t.to, s)
			scratch.Put(s)
		})
	}
	d.removeFraction()
}

// removeFraction rounds the results of the transform with integers, which have eight more bits.
func (d *decoder) removeFraction() {
	const extra = 8
	var tasks []rowTask
	for i := range d.tiles {
		t := &d.tiles[i]
		for j := range t.components {
			if c := &t.codings[j]; !t.isFailed && t.components[j].isCoded && c.wavelet == waveletFixed && c.shown > 1 {
				tasks = appendRows(tasks, t, j)
			}
		}
	}
	d.threads.Each(len(tasks), func(i int) {
		t := &tasks[i]
		p := &t.tile.components[t.index]
		for j, v := range p.values[t.from*p.width() : t.to*p.width()] {
			p.values[t.from*p.width()+j] = (v + 1<<(extra-1)) >> extra
		}
	})
}

// split appends tasks for groups of rows or columns.
//
// Parameters:
//   - tasks: the tasks before.
//   - count: the number of rows or columns.
//   - size: the size of a group.
func (t levelTask) split(tasks []levelTask, count, size int) []levelTask {
	for from := 0; from < count; from += size {
		t.from, t.to = from, min(from+size, count)
		tasks = append(tasks, t)
	}
	return tasks
}

// mixColors does the inverse color transform.
func (d *decoder) mixColors() {
	const colors = 3
	var tasks []rowTask
	for i := range d.tiles {
		t := &d.tiles[i]
		if t.isFailed || d.componentCount < colors || !t.codings[0].mixesColors {
			continue
		}
		first, c := &t.components[0], &t.codings
		if c[0].wavelet != c[1].wavelet || c[0].wavelet != c[2].wavelet ||
			first.area != t.components[1].area || first.area != t.components[2].area {
			continue
		}
		tasks = appendRows(tasks, t, 0)
	}
	d.threads.Each(len(tasks), func(i int) {
		t := &tasks[i]
		p := t.tile.components[:colors]
		from, to := t.from*p[0].width(), t.to*p[0].width()
		switch t.tile.codings[0].wavelet {
		case waveletFloat:
			mixFloat.Best(p[0].floats[from:to], p[1].floats[from:to], p[2].floats[from:to])
		case waveletInteger:
			mixInteger.Best(p[0].values[from:to], p[1].values[from:to], p[2].values[from:to])
		default:
			mixFixed(p[0].values[from:to], p[1].values[from:to], p[2].values[from:to])
		}
	})
}

// appendRows appends tasks for all rows of a component.
//
// Parameters:
//   - tasks: the tasks before.
//   - t: the tile.
//   - index: the component.
func appendRows(tasks []rowTask, t *tile, index int) []rowTask {
	height := t.components[index].height()
	for from := 0; from < height; from += groupRows {
		tasks = append(tasks, rowTask{t, index, from, min(from+groupRows, height)})
	}
	return tasks
}

// These are the inverse color transforms.
var (
	mixFloat   = kernel.New(mixFloatPlain)
	mixInteger = kernel.New(mixIntegerPlain)
)

// mixFloatPlain calculates red, green and blue from a luma and two color differences.
//
// Parameters:
//   - a, b, c: the three components, and then the result.
func mixFloatPlain(a, b, c []float32) {
	b, c = b[:len(a)], c[:len(a)]
	for i, y := range a {
		u, v := b[i], c[i]
		a[i] = y + float32(1.402*v)
		b[i] = y - float32(0.34413*u) - float32(0.71414*v)
		c[i] = y + float32(1.772*u)
	}
}

// mixIntegerPlain is mixFloatPlain for the color transform that has no loss.
//
// Parameters: refer to mixFloatPlain.
func mixIntegerPlain(a, b, c []int32) {
	b, c = b[:len(a)], c[:len(a)]
	for i, y := range a {
		u, v := b[i], c[i]
		green := y - (u+v)>>2
		a[i], b[i], c[i] = green+v, green, green+u
	}
}

// mixFixed is mixFloatPlain with integers.
//
// Parameters: refer to mixFloatPlain.
func mixFixed(a, b, c []int32) {
	const half = 1 << 15
	b, c = b[:len(a)], c[:len(a)]
	for i, y := range a {
		u, v := b[i], c[i]
		a[i] = y + v + (26345*v+half)>>16
		b[i] = y - (22553*u+half)>>16 - (46802*v+half)>>16
		c[i] = y + 2*u + (-14942*u+half)>>16
	}
}

// store writes the samples to the picture.
//
// Parameters:
//   - f: the picture.
func (d *decoder) store(f *avutil.Frame) {
	var tasks []rowTask
	for i := range d.tiles {
		if t := &d.tiles[i]; !t.isFailed {
			for j := range t.components {
				tasks = appendRows(tasks, t, j)
			}
		}
	}
	depth := d.depth
	switch f.PixelFormat {
	case avutil.PixelFormatXYZ12LE, avutil.PixelFormatRGB48LE, avutil.PixelFormatRGBA64LE, avutil.PixelFormatGRAY16LE:
		depth = 16
	}
	d.threads.Each(len(tasks), func(i int) { d.storeRows(f, &tasks[i], depth) })
}

// storeRows writes some rows to the picture.
//
// Parameters:
//   - f: the picture.
//   - t: the rows.
//   - depth: the number of bits of a sample if there are more than 8.
func (d *decoder) storeRows(f *avutil.Frame, t *rowTask, depth int) {
	format := f.PixelFormat.Descriptor()
	planeIndex, step, offset := 0, format.Components, d.channels[t.index]-1
	if format.Flags&avutil.PixelPlanar != 0 {
		planeIndex, step, offset = d.plane(t.index), 1, 0
	} else if offset < 0 {
		offset = t.index
	}
	p, s := &t.tile.components[t.index], d.scales[t.index]
	width, x, y := p.width(), p.left-divideUp(d.image.left, s.x), p.top-divideUp(d.image.top, s.y)
	r := sampleRange{bits: d.depths[t.index]}
	isDeep := d.depth > 8
	if isDeep {
		r.shift = depth - r.bits
	} else {
		r.shift = 8 - r.bits
	}
	line := make([]uint16, width)
	for row := t.from; row < t.to; row++ {
		if t.tile.codings[t.index].wavelet == waveletFloat {
			roundFloat.Best(line, p.floats[row*width:][:width], r)
		} else {
			clipInteger.Best(line, p.values[row*width:][:width], r)
		}
		dst := picture.Row(f, planeIndex, y+row)
		if isDeep {
			spread(avutil.View[uint16](dst)[x*step+offset:], line, step)
		} else {
			spread(dst[x*step+offset:], line, step)
		}
	}
}

// spread writes samples that are not adjacent.
//
// Parameters:
//   - dst: the picture from the first sample.
//   - src: the samples.
//   - step: the distance between two samples in the picture.
func spread[T uint8 | uint16](dst []T, src []uint16, step int) {
	if step == 1 {
		dst = dst[:len(src)]
		for i, v := range src {
			dst[i] = T(v)
		}
		return
	}
	for i, v := range src {
		dst[i*step] = T(v)
	}
}

// A sampleRange tells how to write a sample.
type sampleRange struct {
	bits  int // The number of bits in the file.
	shift int // The number of additional low bits in the picture.
}

// limit returns a sample with the correct number of bits.
//
// Parameters:
//   - v: the sample. Zero is the middle of the range.
func (r sampleRange) limit(v int32) uint16 {
	return uint16(min(max(v+1<<(r.bits-1), 0), 1<<r.bits-1) << r.shift)
}

// These functions convert samples to the values of the picture.
var (
	roundFloat  = kernel.New(roundFloatPlain)
	clipInteger = kernel.New(clipIntegerPlain)
)

// roundFloatPlain converts samples from floating-point numbers.
//
// Parameters:
//   - dst: the result.
//   - src: the samples.
//   - r: the range of the result.
func roundFloatPlain(dst []uint16, src []float32, r sampleRange) {
	dst = dst[:len(src)]
	for i, v := range src {
		dst[i] = r.limit(int32(int64(math.RoundToEven(float64(v)))))
	}
}

// clipIntegerPlain converts samples from integers.
//
// Parameters:
//   - dst: the result.
//   - src: the samples.
//   - r: the range of the result.
func clipIntegerPlain(dst []uint16, src []int32, r sampleRange) {
	dst = dst[:len(src)]
	for i, v := range src {
		dst[i] = r.limit(v)
	}
}
