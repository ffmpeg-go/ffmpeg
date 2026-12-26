// a filter that removes frames that are almost equal to the previous one
// Copyright (c) 2003 Rich Felker
// Copyright (c) 2012 Stefano Sabatini
// Copyright (c) 2026 Dawid Stachowiak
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

// Ported to Go from libavfilter/vf_mpdecimate.c in FFmpeg 9.1.

package picture

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "mpdecimate", Description: "Remove near-duplicate frames.",
		Options: []string{"max", "keep", "hi", "lo", "frac", "mode", "min"}, Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &duplicateRemover{
				FormatFilter: pixels.NewFormatFilter(c, "yuv444p yuv422p yuv420p yuv411p yuv410p yuv440p "+
					"yuvj444p yuvj422p yuvj420p yuvj440p yuva420p gbrp yuva444p yuva422p"),
				limit: o.Int("max", 0, math.MinInt32, math.MaxInt32), keep: o.Int("keep", 0, 0, math.MaxInt32),
				high: o.Int("hi", 64*12, math.MinInt32, math.MaxInt32), low: o.Int("lo", 64*5, math.MinInt32, math.MaxInt32),
				fraction: float32(o.Float("frac", 0.33, 0, 1)), onlyRepeated: o.Int("mode", 0, 0, 1) == 1,
				least: o.Int("min", 1, 1, math.MaxInt32),
			}, nil
		},
	})
}

// duplicateRemover removes the frames that are almost equal to the reference frame. The reference is the last frame that was different.
type duplicateRemover struct {
	pixels.FormatFilter
	limit        int     // The largest number of frames to remove one after the other, or the negative distance of two removed frames.
	keep         int     // The number of equal frames to keep before the filter removes one.
	high, low    int     // Two blocks are different if their difference is larger.
	fraction     float32 // The part of the blocks that can have a difference between low and high.
	onlyRepeated bool    // Send a picture only when it comes again. The option "least" tells how frequently.
	least        int

	reference *avutil.Frame // The last frame that was different, or nil.
	removed   int           // The number of frames that the filter removed one after the other, or the negative number of kept frames.
	kept      int           // The number of equal frames that the filter kept, or -1 after it removed one.
	repeated  int           // The number of frames that are equal to the reference.
}

// Close implements [avfilter.Closer].
func (d *duplicateRemover) Close() {
	if d.reference != nil {
		d.reference.Release()
		d.reference = nil
	}
}

// FilterFrame implements [avfilter.FrameFilter].
func (d *duplicateRemover) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	different := d.reference == nil || d.differs(frame)
	if different {
		d.Close()
		d.reference = frame.Share()
	}
	if d.onlyRepeated {
		frame.Release()
		d.repeated++
		if different {
			d.repeated = 0
		}
		if d.repeated == d.least {
			return d.Context.Outputs[0].Push(d.reference.Share())
		}
		return nil
	}
	switch {
	case different:
		d.kept = 0
	case d.limit > 0 && d.removed >= d.limit || d.limit < 0 && d.removed-1 > d.limit:
	case d.kept >= 0 && d.kept < d.keep:
		d.kept++
	default:
		d.removed, d.kept = max(1, d.removed+1), -1
		frame.Release()
		return nil
	}
	d.removed = min(-1, d.removed-1)
	return d.Context.Outputs[0].Push(frame)
}

// differs tells if a frame is different from the reference.
//
// Parameters:
//   - frame: the frame.
func (d *duplicateRemover) differs(frame *avutil.Frame) bool {
	for plane := range frame.PixelFormat.Descriptor().Planes() {
		if d.planeDiffers(frame, plane) {
			return true
		}
	}
	return false
}

// planeDiffers compares a plane with the reference. It uses blocks of 8x8 values, with a distance of 4 values. Each block has four
// cells of 4x4 values, and thus each cell is in four blocks.
//
// Parameters:
//   - frame: the frame.
//   - plane: the index of the plane.
func (d *duplicateRemover) planeDiffers(frame *avutil.Frame, plane int) bool {
	const left = 8 // FFmpeg does not compare the first columns.
	width, height := pixels.PlaneSize(frame, plane)
	if width < left+8 || height < 8 {
		return false
	}
	permitted := int(float32((width/16)*(height/16)) * d.fraction)
	count := 0
	columns := (width - left) / 4
	above, below := make([]int, columns), make([]int, columns)
	for y := 0; y+4 <= height; y += 4 {
		above, below = below, above
		clear(below)
		for i := range 4 {
			a := pixels.PlaneRow[uint8](frame, plane, y+i, width)[left:]
			b := pixels.PlaneRow[uint8](d.reference, plane, y+i, width)[left:]
			addDifferences(below, a, b)
		}
		if y == 0 {
			continue
		}
		for x := range columns - 1 {
			difference := above[x] + above[x+1] + below[x] + below[x+1]
			if difference > d.high {
				return true
			}
			if difference > d.low {
				count++
			}
		}
		if count > permitted {
			return true
		}
	}
	return false
}

// addDifferences adds the absolute differences of two rows to the sums of the cells.
//
// Parameters:
//   - sums: the sums. Each cell has a width of 4 values.
//   - a, b: the rows.
func addDifferences(sums []int, a, b []uint8) {
	for i := range sums {
		p, q := a[4*i:][:4], b[4*i:][:4]
		sum := 0
		for j, v := range p {
			difference := int(v) - int(q[j])
			sum += max(difference, -difference)
		}
		sums[i] += sum
	}
}
