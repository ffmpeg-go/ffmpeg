// a filter that makes progressive frames with a kernel of several rows
// Copyright (c) 2012 Jeremy Tran
// Copyright (c) 2004 Tobias Diedrich
// Copyright (c) 2003 Donald A. Graft
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from libavfilter/vf_kerndeint.c in FFmpeg 9.1.

package picture

import (
	"errors"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "kerndeint", Description: "Apply kernel deinterlacing to the input.",
		Options: []string{"thresh", "map", "order", "sharp", "twoway"}, Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			k := &kernelDeinterlacer{
				FormatFilter: pixels.NewFormatFilter(c, "yuv420p yuyv422 argb 0rgb abgr 0bgr rgba rgb0 bgra bgr0"),
				threshold:    o.Int("thresh", 10, 0, 255), showMap: o.Bool("map", false),
				sharp: o.Bool("sharp", false), twoWay: o.Bool("twoway", false),
			}
			if o.Bool("order", false) {
				k.order = 1
			}
			return k, nil
		},
	})
}

// kernelDeinterlacer keeps one field of each frame. If a pixel of the other field does not move, the filter keeps it too. If not,
// it calculates the pixel from the rows near it.
type kernelDeinterlacer struct {
	pixels.FormatFilter
	threshold int  // A pixel moves if the difference to the previous frame is larger.
	showMap   bool // Show the calculated pixels in one color.
	order     int  // The first row of the field to replace.
	sharp     bool // Use a kernel with more rows.
	twoWay    bool // Use the rows of the current frame and of the previous one for the replaced field.
	previous  *avutil.Frame
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (k *kernelDeinterlacer) ConfigureInput(in *avfilter.Link) error {
	if in.PixelFormat.Descriptor().PlaneHeight(1, in.Height) < 4 {
		return errors.New("the picture must have a minimum of 4 rows in each plane")
	}
	return nil
}

// Close implements [avfilter.Closer].
func (k *kernelDeinterlacer) Close() {
	if k.previous != nil {
		k.previous.Release()
		k.previous = nil
	}
}

// FilterFrame implements [avfilter.FrameFilter].
func (k *kernelDeinterlacer) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	previous := k.previous
	k.previous = frame.Share()
	if previous != nil {
		defer previous.Release()
	}
	return pixels.Draw(k.Context, frame, func(out *avutil.Frame) {
		out.Interlaced = false
		source, target := pixels.PlaneRows(frame), pixels.PlaneRows(out)
		var last []pixels.RowSet
		if previous != nil {
			last = pixels.PlaneRows(previous)
		}
		for i, src := range source {
			old := pixels.RowSet{Data: make([]byte, src.Width), Width: src.Width, Height: src.Height} // All rows are black.
			if last != nil {
				old = last[i]
			}
			k.fillPlane(target[i], src, old, valueRanges(frame.PixelFormat, i), previous == nil)
		}
	})
}

// valueRange has the smallest and the largest value of a component, and its value in the map.
type valueRange struct{ low, high, mark uint8 }

// valueRanges returns the ranges for four adjacent bytes in a plane.
//
// Parameters:
//   - f: the pixel format.
//   - plane: the index of the plane.
func valueRanges(f avutil.PixelFormat, plane int) [4]valueRange {
	luma, chroma, color := valueRange{16, 235, 235}, valueRange{16, 240, 128}, valueRange{0, 255, 255}
	d := f.Descriptor()
	switch {
	case d.Flags&avutil.PixelRGB != 0:
		return [4]valueRange{color, color, color, color}
	case d.Planes() == 1:
		return [4]valueRange{luma, chroma, luma, chroma}
	case plane == 0:
		return [4]valueRange{luma, luma, luma, luma}
	}
	return [4]valueRange{chroma, chroma, chroma, chroma}
}

// fillPlane calculates a plane.
//
// Parameters:
//   - dst: the plane of the output.
//   - src, old: the planes of the current frame and of the previous one.
//   - ranges: refer to [valueRanges].
//   - first: true if there is no previous frame.
func (k *kernelDeinterlacer) fillPlane(dst, src, old pixels.RowSet, ranges [4]valueRange, first bool) {
	height := src.Height
	dst.Field(k.order == 0).CopyFrom(src.Field(k.order == 0))
	// The kernel is too large for these rows, thus they get a copy of an adjacent row.
	for _, y := range []int{0, 2, height - 2, height - 4} {
		copy(dst.Row(y+k.order), src.Row(y+1-k.order))
	}
	for y := 4 + k.order; y <= height-6+k.order; y += 2 {
		k.fillRow(dst.Row(y), newKernelRows(src, y), newKernelRows(old, y), ranges, first)
	}
}

// kernelRows has the rows of a plane from 4 rows above a position to 4 rows below it.
type kernelRows [9][]byte

// newKernelRows returns the rows near a position.
//
// Parameters:
//   - plane: the plane.
//   - y: the position.
func newKernelRows(plane pixels.RowSet, y int) (rows kernelRows) {
	for i := range rows {
		rows[i] = plane.Row(y - 4 + i)
	}
	return rows
}

// pair returns the sum of two values that have the same distance from the middle row.
//
// Parameters:
//   - distance: the distance.
//   - x: the position in the rows.
func (r *kernelRows) pair(distance, x int) int { return int(r[4-distance][x]) + int(r[4+distance][x]) }

// moves tells if a value is different in the previous frame.
//
// Parameters:
//   - src, old: the rows of the current frame and of the previous one.
//   - x: the position in the rows.
func (k *kernelDeinterlacer) moves(src, old *kernelRows, x int) bool {
	for i := 3; i <= 5; i++ {
		if d := int(src[i][x]) - int(old[i][x]); d > k.threshold || -d > k.threshold {
			return true
		}
	}
	return false
}

// fillRow calculates a row of the replaced field.
//
// Parameters:
//   - dst: receives the values.
//   - src, old: the rows of the current frame and of the previous one.
//   - ranges: refer to [valueRanges].
//   - all: calculate also the values that do not move.
func (k *kernelDeinterlacer) fillRow(dst []byte, src, old kernelRows, ranges [4]valueRange, all bool) {
	copy(dst, src[4])
	all = all || k.threshold == 0
	packed := ranges[0] != ranges[1] || ranges[0].low == 0
	for x := range dst {
		if !all && !k.moves(&src, &old, x) {
			continue
		}
		limits := ranges[x&3]
		switch {
		case !k.showMap:
			dst[x] = uint8(min(max(k.interpolate(&src, &old, x), int(limits.low)), int(limits.high)))
		case packed: // Show the full pixel.
			group := dst[x&^3:]
			for i := range min(len(group), 4) {
				group[i] = ranges[i].mark
			}
		default:
			dst[x] = limits.mark
		}
	}
}

// interpolate calculates a value from the rows near it.
//
// Parameters:
//   - src, old: the rows of the current frame and of the previous one.
//   - x: the position in the rows.
func (k *kernelDeinterlacer) interpolate(src, old *kernelRows, x int) int {
	near, middle, second := src.pair(1, x), int(old[4][x]), old.pair(2, x)
	if k.twoWay {
		middle += int(src[4][x])
		second += src.pair(2, x)
	}
	if !k.sharp {
		return (8*near + 2*middle - second) >> 4
	}
	fourth := 2 * int(old[0][x]) // FFmpeg uses the same row two times.
	if k.twoWay {
		fourth = src.pair(4, x) + old.pair(4, x)
	}
	return int(float64(0.526*float64(near)) + float64(0.170*float64(middle)) - float64(0.116*float64(second)) -
		float64(0.026*float64(src.pair(3, x))) + float64(0.031*float64(fourth)))
}
