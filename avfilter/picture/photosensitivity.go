// removal of flashes
// Copyright (c) 2019, 2020, 2022, 2026 Vladimir Panteleev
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

// Ported to Go from libavfilter/vf_photosensitivity.c in FFmpeg 9.1.

package picture

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "photosensitivity", Description: "Filter out photosensitive epilepsy seizure-inducing flashes.",
		Options: []string{"frames", "threshold", "skip", "bypass", "blend"}, Aliases: map[string]string{"f": "frames", "t": "threshold"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &flashFilter{
				FormatFilter: pixels.NewFormatFilter(c, "rgb24 bgr24"), size: o.Int("frames", 30, 2, 240), skip: o.Int("skip", 1, 1, 1024),
				threshold: int(float32(512 * float32(o.Float("threshold", 1, 0.1, math.MaxFloat32)))), bypass: o.Bool("bypass", false),
				blend: float32(o.Float("blend", 1, 0, 1)),
			}, nil
		},
	})
}

// meanColors contains the mean color of each part of a picture. The picture has 8 rows and 8 columns of parts.
type meanColors [8 * 8][3]uint8

// difference returns the sum of the differences between two pictures.
//
// Parameters:
//   - other: the colors of the other picture.
func (m *meanColors) difference(other *meanColors) (sum int) {
	for i, color := range m {
		for j, v := range color {
			d := int(v) - int(other[i][j])
			sum += max(d, -d)
		}
	}
	return sum
}

// flashFilter keeps the sum of the changes in the last frames smaller than a threshold. If a frame changes the picture too much, the
// filter shows only a part of the change.
type flashFilter struct {
	pixels.FormatFilter
	size      int // The number of frames in the history.
	skip      int // The distance between the pixels that the filter examines.
	threshold int // The permitted change for each frame.
	bypass    bool
	blend     float32

	history []int         // The changes, from the oldest frame to the newest frame.
	last    *avutil.Frame // The last frame of the output.
	colors  meanColors    // The colors of the last frame.
}

// FilterFrame implements [avfilter.FrameFilter].
func (f *flashFilter) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	defer frame.Release()
	before, limit := 0, math.MaxInt32 // The weighted sum of the last changes, and its limit.
	if count := len(f.history); count > 0 {
		for i, change := range f.history {
			before += i * change
		}
		before /= count
		limit = f.threshold * count
	}
	colors := f.examine(frame)
	change := colors.difference(&f.colors)
	sum := before + change
	fixed, part := sum, float32(1)
	if sum < limit || f.last == nil || f.bypass {
		f.Close()
		f.last, f.colors = frame.Share(), colors
	} else {
		part = float32(float32(limit-before) / float32(sum-before) * f.blend)
		change = 0
		if part > 0 {
			if err := f.last.MakeWritable(); err != nil {
				return err
			}
			mixPictures(f.last, frame, int(part*256))
			colors = f.examine(f.last)
			change = colors.difference(&f.colors)
			f.colors = colors
		}
		fixed = before + change
	}
	if len(f.history) == f.size {
		f.history = f.history[1:]
	}
	f.history = append(f.history, change)

	out := f.last.Share()
	out.CopyProperties(frame)
	relative := func(v int) float64 { return float64(float32(v) / float32(limit)) }
	note(out, "photosensitivity.badness", relative(sum))
	note(out, "photosensitivity.fixed-badness", relative(fixed))
	note(out, "photosensitivity.frame-badness", relative(change))
	note(out, "photosensitivity.factor", float64(part))
	return in.Dst.Outputs[0].Push(out)
}

// examine calculates the mean colors of a picture.
//
// Parameters:
//   - frame: the picture.
func (f *flashFilter) examine(frame *avutil.Frame) (colors meanColors) {
	const parts = 8
	for i := range colors {
		column, row := i%parts, i/parts
		left, right := frame.Width*column/parts, frame.Width*(column+1)/parts
		top, bottom := frame.Height*row/parts, frame.Height*(row+1)/parts
		var sums [3]int
		count := 0
		for y := top; y < bottom; y += f.skip {
			line := pixels.PlaneRow[uint8](frame, 0, y, 3*frame.Width)[3*left : 3*right]
			for x := 0; x+2 < len(line); x += 3 * f.skip {
				sums[0] += int(line[x])
				sums[1] += int(line[x+1])
				sums[2] += int(line[x+2])
				count++
			}
		}
		for j, sum := range sums {
			colors[i][j] = uint8(sum / max(count, 1))
		}
	}
	return colors
}

// mixPictures moves the values of a picture nearer to the values of another picture.
//
// Parameters:
//   - dst: the picture that changes.
//   - src: the other picture.
//   - part: the weight of the other picture, from 0 to 256.
func mixPictures(dst, src *avutil.Frame, part int) {
	sources := pixels.PlaneRows(src)
	own, other := uint32(256-part), uint32(part)
	for i, plane := range pixels.PlaneRows(dst) {
		for y := range plane.Height {
			row, source := plane.Row(y), sources[i].Row(y)
			for x, v := range source[:len(row)] {
				row[x] = uint8((uint32(row[x])*own + uint32(v)*other) >> 8)
			}
		}
	}
}

// Close implements [avfilter.Closer].
func (f *flashFilter) Close() {
	if f.last != nil {
		f.last.Release()
		f.last = nil
	}
}
