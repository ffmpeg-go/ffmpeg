// filter that makes the steps in smooth areas less visible
// Copyright (c) 2010 Nolan Lum <nol888@gmail.com>
// Copyright (c) 2009 Loren Merritt <lorenm@u.washington.edu>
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

// Ported to Go from libavfilter/vf_gradfun.c in FFmpeg 9.1.

package picture

import (
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "gradfun", Description: "Debands video quickly using gradients.", Options: []string{"strength", "radius"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &gradientFixer{
				FormatFilter: pixels.NewFormatFilter(c, "yuv410p yuv420p gray yuv444p yuv422p yuv411p yuv440p gbrp"),
				threshold:    int32((1 << 15) / float32(o.Float("strength", 1.2, 0.51, 64))), radius: evenRadius(o.Int("radius", 16, 4, 32)),
			}, nil
		},
	})
}

// evenRadius returns a permitted radius near a number.
//
// Parameters:
//   - v: the number.
func evenRadius(v int) int { return min(max((v+1)&^1, 4), 32) }

// gradientFixer moves each value to the mean value of the area around it if the difference is small. Then it adds a pattern.
type gradientFixer struct {
	pixels.FormatFilter
	threshold int32 // The difference 128 multiplied by 65536, divided by the largest change.
	radius    int
	sums      []uint16 // For each row of the area, the sums of blocks with 2x2 values above it.
	mean      []uint16
}

// gradientMargin is the number of elements before the first mean value.
const gradientMargin = 16

// gradientPattern is the pattern that the filter adds. The unit is 1/128 of a value.
var gradientPattern = [8][8]uint16{
	{0x00, 0x60, 0x18, 0x78, 0x06, 0x66, 0x1E, 0x7E},
	{0x40, 0x20, 0x58, 0x38, 0x46, 0x26, 0x5E, 0x3E},
	{0x10, 0x70, 0x08, 0x68, 0x16, 0x76, 0x0E, 0x6E},
	{0x50, 0x30, 0x48, 0x28, 0x56, 0x36, 0x4E, 0x2E},
	{0x04, 0x64, 0x1C, 0x7C, 0x02, 0x62, 0x1A, 0x7A},
	{0x44, 0x24, 0x5C, 0x3C, 0x42, 0x22, 0x5A, 0x3A},
	{0x14, 0x74, 0x0C, 0x6C, 0x12, 0x72, 0x0A, 0x6A},
	{0x54, 0x34, 0x4C, 0x2C, 0x52, 0x32, 0x4A, 0x2A},
}

// FilterFrame implements [avfilter.FrameFilter].
func (g *gradientFixer) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Edit(g.Context, frame, func(frame *avutil.Frame) {
		d := frame.PixelFormat.Descriptor()
		for plane, rows := range pixels.PlaneRows(frame) {
			radius := g.radius
			if plane > 0 {
				radius = evenRadius((radius>>d.ChromaShiftX + radius>>d.ChromaShiftY) / 2)
			}
			if min(rows.Width, rows.Height) > 2*radius {
				g.filterPlane(rows, radius)
			}
		}
	})
}

// filterPlane changes a plane.
//
// Parameters:
//   - rows: the plane.
//   - radius: half of the size of the area. It must be an even number.
func (g *gradientFixer) filterPlane(rows pixels.RowSet, radius int) {
	half := rows.Width / 2
	if need := half * (radius + 1); len(g.sums) < need {
		g.sums = make([]uint16, need)
		g.mean = make([]uint16, gradientMargin+half+1)
	}
	line := func(i int) []uint16 { return g.sums[i*half:][:half] }
	mean := g.mean[gradientMargin:]
	first := line(radius) // The row above the picture is zero.
	clear(first)
	above := first
	for i := range radius {
		addBlocks.Best(mean[:half], line(i), above, rows.Row(2*i), rows.Row(2*i+1))
		above = line(i)
	}
	fix := func(y int) {
		row := rows.Row(y)
		fixGradient.Best(row, g.mean[gradientMargin-radius/2:], &gradientPattern[y&7], g.threshold)
	}
	for y := radius; y < rows.Height; y += 2 {
		if y+1 < rows.Height-radius {
			i := (y + radius) / 2 % radius
			addBlocks.Best(mean[:half], line(i), line((i+radius-1)%radius), rows.Row(y+radius), rows.Row(y+radius+1))
			g.spread(half, (rows.Width+radius+1)/2, radius)
		}
		if y == radius {
			for first := range radius {
				fix(first)
			}
		}
		fix(y)
		if y+1 < rows.Height {
			fix(y + 1)
		}
	}
}

// spread changes the sums of the columns to the mean values of the areas.
//
// Parameters:
//   - width: the number of sums.
//   - end: the end of the results, plus the radius.
//   - radius: refer to [gradientFixer.filterPlane].
func (g *gradientFixer) spread(width, end, radius int) {
	mean := g.mean[gradientMargin:]
	factor := uint32(1<<21) / uint32(radius*radius)
	sum := uint32(0)
	for _, v := range mean[:radius] {
		sum += uint32(v)
	}
	for x := radius; x < width; x++ {
		sum += uint32(mean[x]) - uint32(mean[x-radius])
		mean[x-radius] = uint16(sum * factor >> 16)
	}
	fillRow(mean[width-radius:end-radius], uint16(sum*factor>>16))
	fillRow(g.mean[gradientMargin-radius/2:gradientMargin], mean[0])
}

// The functions for the rows have versions with vectors.
var (
	addBlocks   = kernel.New(addBlocksPlain)
	fixGradient = kernel.New(fixGradientPlain)
)

// addBlocksPlain adds a row of blocks with 2x2 values to the sums of the blocks above it.
//
// Parameters:
//   - change: receives the difference between the new sum and the old sum.
//   - sums: has the old sums and receives the new sums.
//   - above: the sums without this row.
//   - first, second: the two rows of values.
func addBlocksPlain(change, sums, above []uint16, first, second []uint8) {
	sums, above = sums[:len(change)], above[:len(change)]
	first, second = first[:2*len(change)], second[:2*len(change)]
	for x := range change {
		sum := above[x] + uint16(first[2*x]) + uint16(first[2*x+1]) + uint16(second[2*x]) + uint16(second[2*x+1])
		change[x] = sum - sums[x]
		sums[x] = sum
	}
}

// fixGradientPlain changes a row.
//
// Parameters:
//   - row: the row.
//   - mean: the mean values. Each one is for two values of the row.
//   - pattern: the pattern to add.
//   - threshold: refer to [gradientFixer].
func fixGradientPlain(row []uint8, mean []uint16, pattern *[8]uint16, threshold int32) {
	for x, v := range row {
		value := int32(v) << 7
		difference := int32(mean[x/2]) - value
		weight := max(0, 127-max(difference, -difference)*threshold>>16)
		value += weight*weight*difference>>14 + int32(pattern[x&7])
		row[x] = uint8(min(max(value>>7, 0), 255))
	}
}
