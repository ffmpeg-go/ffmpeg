// filters that depend only on the value of one component
// Copyright (c) 2017-2022 Paul B Mahol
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

// Ported to Go from libavfilter/vf_limiter.c, libavfilter/vf_lumakey.c, libavfilter/vf_pixelize.c and libavfilter/vf_maskfun.c in FFmpeg 9.1.

package picture

import (
	"fmt"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "limiter", Description: "Limit pixels components to the specified range.", Options: []string{"min", "max", "planes"},
		Commands: avfilter.AllOptions,
		Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			names := map[string]int{"auto": -1}
			low, high := o.NamedInt("min", 0, -1, 65535, names), o.NamedInt("max", 65535, -1, 65535, names)
			return &limiter{newPlaneFilter(c, o), low, high}, nil
		},
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "lumakey", Description: "Turns a certain luma into transparency.", Options: []string{"threshold", "tolerance", "softness"},
		Commands: avfilter.AllOptions,
		Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &lumaKey{
				FormatFilter: pixels.NewFormatFilter(c, "yuva444p yuva422p yuva420p "+pixels.YUVAlphaFormats16),
				threshold:    o.Float("threshold", 0, 0, 1), tolerance: o.Float("tolerance", 0.01, 0, 1), softness: o.Float("softness", 0, 0, 1),
			}, nil
		},
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "pixelize", Description: "Pixelize video.", Options: []string{"width", "height", "mode", "planes"},
		Commands: avfilter.AllOptions,
		Aliases:  map[string]string{"w": "width", "h": "height", "m": "mode", "p": "planes"},
		Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			p := &pixelize{planeFilter: newPlaneFilter(c, o), width: o.Int("width", 16, 1, 1024), height: o.Int("height", 16, 1, 1024)}
			p.mode = avutil.Choice(o, "mode", blockMean, map[string]blockMode{"avg": blockMean, "min": blockSmallest, "max": blockLargest})
			return p, nil
		},
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "maskfun", Description: "Create Mask.", Options: []string{"low", "high", "planes", "fill", "sum"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			number := func(name string, value int) int { return o.Int(name, value, 0, 65535) }
			return &maskMaker{planeFilter: newPlaneFilter(c, o), low: number("low", 10), high: number("high", 10), fill: number("fill", 0), mean: number("sum", 10)}, nil
		},
	})
}

// limiter limits the values to a range.
type limiter struct {
	planeFilter
	low, high int // A value of -1 selects the usual limit of the color range.
}

// limits returns the range for a plane.
//
// Parameters:
//   - frame: the picture.
//   - plane: the index of the plane.
func (l *limiter) limits(frame *avutil.Frame, plane int) (low, high int) {
	d := frame.PixelFormat.Descriptor()
	depth := d.Component[0].Depth
	largest := 1<<depth - 1
	low, high = 0, largest
	if frame.Color.Range == avutil.RangeLimited && d.Flags&avutil.PixelRGB == 0 && plane != 3 {
		low, high = 16<<(depth-8), 240<<(depth-8)
		if plane == 0 {
			high = 235 << (depth - 8)
		}
	}
	if l.low >= 0 {
		low = min(l.low, largest)
	}
	if l.high >= 0 {
		high = min(l.high, largest)
	}
	return low, high
}

// FilterFrame implements [avfilter.FrameFilter].
func (l *limiter) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) (err error) {
	l.each(frame, func(plane int) {
		if low, high := l.limits(frame, plane); low > high {
			err = fmt.Errorf("the smallest value %d is larger than the largest value %d", low, high)
		}
	})
	if err != nil {
		frame.Release()
		return err
	}
	return pixels.Edit(l.Context, frame, func(frame *avutil.Frame) {
		wide := frame.PixelFormat.Descriptor().Component[0].Depth > 8
		l.each(frame, func(plane int) {
			low, high := l.limits(frame, plane)
			width, height := pixels.PlaneSize(frame, plane)
			for y := range height {
				if wide {
					limitWords.Best(pixels.PlaneRow[uint16](frame, plane, y, width), uint16(low), uint16(high))
				} else {
					limitBytes.Best(pixels.PlaneRow[uint8](frame, plane, y, width), uint8(low), uint8(high))
				}
			}
		})
	})
}

// The functions that limit a row have versions with vectors.
var (
	limitBytes = kernel.New(limitRow[uint8])
	limitWords = kernel.New(limitRow[uint16])
)

// limitRow limits the values of a row.
//
// Parameters:
//   - row: the values.
//   - low, high: the smallest and the largest permitted value.
func limitRow[T uint8 | uint16](row []T, low, high T) {
	for x, v := range row {
		row[x] = min(max(v, low), high)
	}
}

// lumaKey makes the pixels with some values of luma transparent.
type lumaKey struct {
	pixels.FormatFilter
	threshold, tolerance, softness float64
	alpha                          []int32 // The new alpha for each value of luma. It is negative if alpha does not change.
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (l *lumaKey) ConfigureInput(in *avfilter.Link) error {
	limit := 1<<in.PixelFormat.Descriptor().Component[0].Depth - 1
	scaled := func(v float64) int { return min(max(int(v*float64(limit)), 0), limit) }
	low, high, soft := scaled(l.threshold-l.tolerance), scaled(l.threshold+l.tolerance), int(l.softness*float64(limit))
	l.alpha = make([]int32, limit+1)
	for luma := range l.alpha {
		alpha := -1
		switch {
		case luma >= low && luma <= high:
			alpha = 0
		case luma < low && luma > low-soft:
			alpha = limit - (luma-low+soft)*limit/soft
		case luma > high && luma < high+soft:
			alpha = (luma - high) * limit / soft
		}
		l.alpha[luma] = int32(alpha)
	}
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (l *lumaKey) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Edit(l.Context, frame, func(frame *avutil.Frame) {
		for y := range frame.Height {
			if frame.PixelFormat.Descriptor().Component[0].Depth > 8 {
				replaceAlpha(pixels.PlaneRow[uint16](frame, 3, y, frame.Width), pixels.PlaneRow[uint16](frame, 0, y, frame.Width), l.alpha)
			} else {
				replaceAlpha(pixels.PlaneRow[uint8](frame, 3, y, frame.Width), pixels.PlaneRow[uint8](frame, 0, y, frame.Width), l.alpha)
			}
		}
	})
}

// replaceAlpha changes the alpha of a row.
//
// Parameters:
//   - alpha: the alpha values.
//   - luma: the luma values.
//   - table: refer to [lumaKey].
func replaceAlpha[T uint8 | uint16](alpha, luma []T, table []int32) {
	for x, v := range luma[:len(alpha)] {
		if v := table[min(int(v), len(table)-1)]; v >= 0 {
			alpha[x] = T(v)
		}
	}
}

// blockMode is the calculation of the color of a block.
type blockMode int

const (
	blockMean blockMode = iota
	blockSmallest
	blockLargest
)

// pixelize replaces blocks of pixels with only one color.
type pixelize struct {
	planeFilter
	width, height int // The size of a block.
	mode          blockMode
	results       []uint64 // A number for each block in a row of blocks.
}

// FilterFrame implements [avfilter.FrameFilter].
func (p *pixelize) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	d := frame.PixelFormat.Descriptor()
	// The number of pixels in a block must be a multiple of the number for one chroma value.
	chromaWidth, chromaHeight := max(1, p.width>>d.ChromaShiftX), max(1, p.height>>d.ChromaShiftY)
	return pixels.Edit(p.Context, frame, func(frame *avutil.Frame) {
		p.each(frame, func(plane int) {
			width, height := chromaWidth, chromaHeight
			if plane == 0 || plane == 3 {
				width, height = chromaWidth<<d.ChromaShiftX, chromaHeight<<d.ChromaShiftY
			}
			if d.Component[0].Depth > 8 {
				fillBlocks[uint16](p, frame, plane, width, height)
			} else {
				fillBlocks[uint8](p, frame, plane, width, height)
			}
		})
	})
}

// fillBlocks gives all values in a block the same value.
//
// Parameters:
//   - p: the filter.
//   - frame: the picture.
//   - plane: the index of the plane.
//   - blockWidth, blockHeight: the size of a block in the plane.
func fillBlocks[T uint8 | uint16](p *pixelize, frame *avutil.Frame, plane, blockWidth, blockHeight int) {
	width, height := pixels.PlaneSize(frame, plane)
	for top := 0; top < height; top += blockHeight {
		bottom := min(top+blockHeight, height)
		p.results = p.results[:0]
		first := pixels.PlaneRow[T](frame, plane, top, width)
		for x := 0; x < width; x += blockWidth {
			start := uint64(first[x])
			if p.mode == blockMean {
				start = 0
			}
			p.results = append(p.results, start)
		}
		for y := top; y < bottom; y++ {
			row := pixels.PlaneRow[T](frame, plane, y, width)
			for i, result := range p.results {
				block := row[i*blockWidth : min((i+1)*blockWidth, width)]
				p.results[i] = combineBlock(result, block, p.mode)
			}
		}
		for i, result := range p.results {
			block := first[i*blockWidth : min((i+1)*blockWidth, width)]
			if p.mode == blockMean {
				result /= uint64(len(block) * (bottom - top))
			}
			for x := range block {
				block[x] = T(result)
			}
		}
		for y := top + 1; y < bottom; y++ {
			copy(pixels.PlaneRow[T](frame, plane, y, width), first)
		}
	}
}

// combineBlock adds one row of a block to a result.
//
// Parameters:
//   - result: the result of the rows before this one.
//   - row: the values.
//   - mode: the calculation.
func combineBlock[T uint8 | uint16](result uint64, row []T, mode blockMode) uint64 {
	switch mode {
	case blockMean:
		for _, v := range row {
			result += uint64(v)
		}
	case blockSmallest:
		for _, v := range row {
			result = min(result, uint64(v))
		}
	case blockLargest:
		for _, v := range row {
			result = max(result, uint64(v))
		}
	}
	return result
}

// maskMaker makes the dark pixels black and the bright pixels white. A picture that is too bright becomes a picture with one color.
type maskMaker struct {
	planeFilter
	low, high int // Values up to low become 0. Values above high become the largest value.
	fill      int // The value of all pixels of a picture that is too bright.
	mean      int // The mean value of a picture that is too bright.
	table     *pixels.Table
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (m *maskMaker) ConfigureInput(in *avfilter.Link) error {
	depth := in.PixelFormat.Descriptor().Component[0].Depth
	m.table = pixels.NewTable(depth, func(v int) int {
		switch {
		case v <= m.low:
			return 0
		case v > m.high:
			return 1<<depth - 1
		}
		return v
	})
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (m *maskMaker) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	if m.tooBright(frame) {
		return m.pushFill(frame)
	}
	return pixels.Edit(m.Context, frame, func(frame *avutil.Frame) {
		rows := pixels.PlaneRows(frame)
		size := frame.PixelFormat.Descriptor().Component[0].Step
		m.each(frame, func(plane int) {
			for y := range rows[plane].Height {
				m.table.Apply(rows[plane].Row(y), size)
			}
		})
	})
}

// tooBright compares the sum of the selected planes with the limit.
//
// Parameters:
//   - frame: the picture.
func (m *maskMaker) tooBright(frame *avutil.Frame) bool {
	sum, limit := 0, 0
	wide := frame.PixelFormat.Descriptor().Component[0].Depth > 8
	m.each(frame, func(plane int) {
		width, height := pixels.PlaneSize(frame, plane)
		limit += m.mean * width * height
		for y := range height {
			if wide {
				sum += sumRow(pixels.PlaneRow[uint16](frame, plane, y, width))
			} else {
				sum += sumRow(pixels.PlaneRow[uint8](frame, plane, y, width))
			}
		}
	})
	return m.selected != 0 && sum >= limit
}

// pushFill sends a picture with one color.
//
// Parameters:
//   - frame: the picture that it replaces.
func (m *maskMaker) pushFill(frame *avutil.Frame) error {
	defer frame.Release()
	link := m.Context.Outputs[0]
	out, err := link.NewVideoFrame()
	if err != nil {
		return err
	}
	out.PTS = frame.PTS
	depth := out.PixelFormat.Descriptor().Component[0].Depth
	fill := min(m.fill, 1<<depth-1)
	for _, rows := range pixels.PlaneRows(out) {
		for y := range rows.Height {
			if depth > 8 {
				fillRow(avutil.View[uint16](rows.Row(y)), uint16(fill))
			} else {
				fillRow(rows.Row(y), uint8(fill))
			}
		}
	}
	return link.Push(out)
}
