// Measurement of block artifacts
// Copyright (c) 2021 Thilo Borgmann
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

// Ported to Go from libavfilter/vf_blockdetect.c in FFmpeg 9.1.

package picture

import (
	"slices"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "blockdetect", Description: "Blockdetect filter.", Options: []string{"period_min", "period_max", "planes"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &blockDetector{
				planeFilter: planeFilter{pixels.NewFormatFilter(c, "gray gbrp gbrap yuvj411p "+pixels.YUVFormats8), o.Int("planes", 1, 0, 15)},
				shortest:    o.Int("period_min", 3, 2, 32), longest: o.Int("period_max", 24, 2, 64),
			}, nil
		},
	})
}

// blockDetector measures how much stronger the edges at the borders of the blocks are than the other edges.
type blockDetector struct {
	planeFilter
	shortest, longest int // The limits for the size of a block.
	// gradients has one number for each pixel. The first row has the sums of the columns, and the first column has the sums
	// of the rows. As in FFmpeg, the sums continue from one frame to the next.
	gradients []float32
	sum       float64
	frames    int
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (b *blockDetector) ConfigureInput(in *avfilter.Link) error {
	b.gradients = make([]float32, in.Width*in.Height)
	return nil
}

// Close implements [avfilter.Closer].
func (b *blockDetector) Close() {
	if b.frames > 0 {
		b.Context.Log("%s", avutil.Format("block mean: %.7f", b.sum/float64(b.frames)))
	}
}

// FilterFrame implements [avfilter.FrameFilter].
func (b *blockDetector) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	total, planes := float32(0), 0
	b.each(frame, func(plane int) {
		planes++
		total += b.measure(frame, plane)
	})
	if planes > 0 {
		total /= float32(planes)
	}
	b.sum += float64(total)
	b.frames++
	note(frame, "block", float64(total))
	return b.Context.Outputs[0].Push(frame)
}

// measure returns the strength of the blocks in a plane.
//
// Parameters:
//   - frame: the picture.
//   - plane: the index of the plane.
func (b *blockDetector) measure(frame *avutil.Frame, plane int) float32 {
	width, height := pixels.PlaneSize(frame, plane)
	if width == 0 || height == 0 {
		return 0
	}
	columns := b.gradients[:width]
	for y := 1; y < height; y++ {
		row := pixels.PlaneRow[uint8](frame, plane, y, width)
		out := b.gradients[y*width:][:width]
		for x := 3; x < width-4; x++ {
			out[x] = blockEdge((*[8]uint8)(row[x-3:]))
			columns[x] += out[x]
		}
	}
	strength := b.findPeriod(columns, 0)

	rows := make([]float32, height)
	for y := 3; y < height-4; y++ {
		var near [8][]uint8
		for i := range near {
			near[i] = pixels.PlaneRow[uint8](frame, plane, y-3+i, width)
		}
		out := b.gradients[y*width:][:width]
		for x := 1; x < width; x++ {
			out[x] = blockEdge(&[8]uint8{near[0][x], near[1][x], near[2][x], near[3][x], near[4][x], near[5][x], near[6][x], near[7][x]})
			out[0] += out[x]
		}
	}
	for y := range rows {
		rows[y] = b.gradients[y*width]
	}
	return b.findPeriod(rows, strength)
}

// blockEdge returns the difference between the two values in the middle in relation to the differences between the others.
//
// Parameters:
//   - v: the values.
func blockEdge(v *[8]uint8) float32 {
	difference := func(i int) int { return distance(int(v[i]), int(v[i+1])) }
	others := difference(0) + difference(1) + difference(2) + difference(4) + difference(5) + difference(6)
	return float32(difference(3)) / float32(max(others, 1))
}

// findPeriod returns the strength of the edges for the size of the blocks that gives the largest strength.
//
// Parameters:
//   - sums: the sum of the edges for each position.
//   - strength: the lower limit of the result.
func (b *blockDetector) findPeriod(sums []float32, strength float32) float32 {
	for period := b.shortest; period <= b.longest; period++ {
		inside, border := float32(0), float32(0)
		insides, borders := 0, 0
		for i := 3; i < len(sums)-4; i++ {
			if i%period == period-1 {
				border += slices.Max(sums[i-1 : i+2])
				borders++
			} else {
				inside += sums[i]
				insides++
			}
		}
		if borders > 0 && insides > 0 {
			// In a picture without edges, the result is not a number. Then the next size replaces it.
			if v := (border / float32(borders)) / (inside / float32(insides)); !(strength > v) {
				strength = v
			}
		}
	}
	return strength
}
