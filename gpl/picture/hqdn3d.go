// a filter that removes noise with the pixels around each pixel and with the previous frame
// Copyright (c) 2003 Daniel Moreno
// Copyright (c) 2010 Baptiste Coudurier
// Copyright (c) 2012 Loren Merritt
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

// Ported to Go from libavfilter/vf_hqdn3d.c in FFmpeg 9.1.

package picture

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "hqdn3d", Description: "Apply a High Quality 3D Denoiser.", Timeline: avfilter.InternalTimeline,
		Options: []string{"luma_spatial", "chroma_spatial", "luma_tmp", "chroma_tmp"}, Commands: avfilter.AllOptions,
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			d := &denoiser{FormatFilter: pixels.NewFormatFilter(c, "yuv420p yuv422p yuv444p yuv410p yuv411p yuv440p "+
				"yuvj420p yuvj422p yuvj444p yuvj440p "+pixels.YUVFormats16)}
			// The default of each strength depends on the other ones. The value zero selects the default.
			strength := func(name string, value float64) float64 {
				if v := o.Float(name, 0, 0, math.MaxFloat64); v != 0 {
					return v
				}
				d.defaults = append(d.defaults, name)
				return value
			}
			luma := strength("luma_spatial", 4)
			chroma := strength("chroma_spatial", 3*luma/4)
			lumaTime := strength("luma_tmp", 6*luma/4)
			d.strengths = [2]denoiseStrength{{luma, lumaTime}, {chroma, strength("chroma_tmp", lumaTime*chroma/luma)}}
			return d, nil
		},
	})
}

// denoiseStrength has the strengths of the filter for the pixels near each other and for the previous frame.
type denoiseStrength struct{ space, time float64 }

// denoiser moves each value to the values of its neighbors and to the value in the previous frame. A small difference is
// probably noise, thus it has a large effect. All calculations use 16 bits.
type denoiser struct {
	pixels.FormatFilter
	strengths [2]denoiseStrength // For luma and for chroma.
	defaults  []string           // The options without a value.
	depth     int
	space     [2]*denoiseTable
	time      [2]*denoiseTable
	above     []uint16    // The results in the row above.
	previous  [3][]uint16 // The results in the previous frame, for each plane.
}

// denoiseTable has the correction for each difference of two values. The difference zero is in the middle.
type denoiseTable struct {
	shift  int // The number of low bits of the difference to ignore.
	values [2 * denoiseTableCenter]int16
}

// denoiseTableCenter is the position of the difference zero. With less than 16 bits, the filter uses only a part of the table.
const denoiseTableCenter = 1 << 16

// newDenoiseTable calculates a table.
//
// Parameters:
//   - strength: a larger strength gives a larger correction.
//   - depth: the number of bits in the values of the picture.
func newDenoiseTable(strength float64, depth int) *denoiseTable {
	bits := 4
	if depth == 16 {
		bits = 8
	}
	t := &denoiseTable{shift: 8 - bits}
	gamma := libm.Log(0.25) / libm.Log(1-min(strength, 252)/255-0.00001)
	first := -256 << bits
	for i := first; i < 256<<bits; i++ {
		difference := float64(i<<(9-bits)+1<<(8-bits)-1) / 512 // This is the middle of all differences with the same position.
		similar := max(0, 1-math.Abs(difference)/255)
		t.values[denoiseTableCenter+i] = int16(math.RoundToEven(float64(libm.Pow(similar, gamma)*256) * difference))
	}
	// FFmpeg uses the first element also as a flag.
	t.values[denoiseTableCenter+first] = 1
	return t
}

// correct moves a value to a different one.
//
// Parameters:
//   - v: the value.
//   - other: the value of a neighbor.
func (t *denoiseTable) correct(v, other int32) int32 {
	return v + int32(t.values[uint32((other-v)>>(t.shift&7)+denoiseTableCenter)%(2*denoiseTableCenter)])
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (d *denoiser) ConfigureInput(in *avfilter.Link) error {
	d.depth = in.PixelFormat.Descriptor().Component[0].Depth
	for i, s := range d.strengths {
		d.space[i], d.time[i] = newDenoiseTable(s.space, d.depth), newDenoiseTable(s.time, d.depth)
	}
	d.above, d.previous = make([]uint16, in.Width), [3][]uint16{}
	return nil
}

// Succeed implements [avfilter.Successor]. A command does not change the strengths that depend on the changed one.
func (d *denoiser) Succeed(previous avfilter.Filter) {
	old := previous.(*denoiser)
	d.previous = old.previous
	for _, name := range d.defaults {
		switch name {
		case "luma_spatial":
			d.space[0] = old.space[0]
		case "chroma_spatial":
			d.space[1] = old.space[1]
		case "luma_tmp":
			d.time[0] = old.time[0]
		case "chroma_tmp":
			d.time[1] = old.time[1]
		}
	}
}

// FilterFrame implements [avfilter.FrameFilter].
func (d *denoiser) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	clean := pixels.Edit
	if d.Context.Disabled {
		// The filter must know the previous frame when it is on again.
		clean = cleanCopy
	}
	return clean(d.Context, frame, func(frame *avutil.Frame) {
		for plane := range d.previous {
			if d.depth > 8 {
				denoisePlane[uint16](d, frame, plane)
			} else {
				denoisePlane[uint8](d, frame, plane)
			}
		}
	})
}

// cleanCopy changes a copy of a frame, but it sends the initial frame. The parameters are the same as for [pixels.Edit].
func cleanCopy(c *avfilter.Context, frame *avutil.Frame, change func(frame *avutil.Frame)) error {
	other := frame.Share()
	defer other.Release()
	if err := other.MakeWritable(); err != nil {
		frame.Release()
		return err
	}
	change(other)
	return c.Outputs[0].Push(frame)
}

// denoisePlane removes the noise of a plane.
//
// Parameters:
//   - d: the filter.
//   - frame: the picture.
//   - plane: the index of the plane.
func denoisePlane[T uint8 | uint16](d *denoiser, frame *avutil.Frame, plane int) {
	width, height := pixels.PlaneSize(frame, plane)
	space, time := d.space[min(plane, 1)], d.time[min(plane, 1)]
	unused := (16 - d.depth) & 15
	load := func(v T) int32 { return int32(v)<<unused + (1<<unused-1)>>1 }
	// remember keeps a result for the next frame and converts it to the depth of the picture.
	remember := func(previous *uint16, result int32) T {
		*previous = uint16(result)
		return T(uint32(result) >> unused)
	}
	first := d.previous[plane] == nil
	if first {
		d.previous[plane] = make([]uint16, width*height)
	}
	for y := range height {
		row, previous, above := pixels.PlaneRow[T](frame, plane, y, width), d.previous[plane][y*width:][:width], d.above[:width]
		if first {
			for x, v := range row {
				previous[x] = uint16(load(v))
			}
		}
		left := load(row[0])
		if y == 0 {
			for x, v := range row {
				left = space.correct(load(v), left)
				above[x] = uint16(left)
				row[x] = remember(&previous[x], time.correct(left, int32(previous[x])))
			}
			continue
		}
		for x, v := range row {
			if x > 0 { // The table can also have a correction for the difference zero.
				left = space.correct(load(v), left)
			}
			result := space.correct(left, int32(above[x]))
			above[x] = uint16(result)
			row[x] = remember(&previous[x], time.correct(result, int32(previous[x])))
		}
	}
}
