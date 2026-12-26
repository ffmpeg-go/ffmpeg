// filters that compare a frame with the frames near it
// Copyright (c) 2018 Paul B Mahol
// Copyright (c) 2019 Paul B Mahol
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

// Ported to Go from libavfilter/vf_lagfun.c and libavfilter/vf_amplify.c in FFmpeg 9.1.

package picture

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	const floats = "grayf32 gbrpf32 gbrapf32"
	avfilter.Register(&avfilter.Descriptor{
		Name: "lagfun", Description: "Slowly update darker pixels.", Options: []string{"decay", "planes"},
		Commands: avfilter.AllOptions,
		Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.InternalTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			l := &lag{planeFilter: newPlaneFilter(c, o), decay: float32(o.Float("decay", 0.95, 0, 1))}
			l.Formats = pixels.GrayFormats + "yuv410p yuv411p yuv420p yuv422p yuv440p yuv444p yuvj420p yuvj422p yuvj440p yuvj444p yuvj411p " +
				pixels.YUVFormats16 + "gbrp gbrp9 gbrp10 gbrp12 gbrp14 gbrp16 " + floats
			return l, nil
		},
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "amplify", Description: "Amplify changes between successive video frames.",
		Commands: avfilter.Except("radius"),
		Options:  []string{"radius", "factor", "threshold", "tolerance", "low", "high", "planes"},
		Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.InternalTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			number := func(name string, value float64) float32 { return float32(o.Float(name, value, 0, math.MaxUint16)) }
			a := &amplify{
				planeFilter: planeFilter{pixels.NewFormatFilter(c, blurFormats+floats), o.Int("planes", 7, 0, 15)},
				radius:      o.Int("radius", 2, 1, 63), factor: number("factor", 2),
				threshold: number("threshold", 10), tolerance: number("tolerance", 0),
				low: number("low", math.MaxUint16), high: number("high", math.MaxUint16),
			}
			a.size = 2*a.radius + 1
			return a, nil
		},
	})
}

// lag makes the bright pixels dark only slowly.
type lag struct {
	planeFilter
	decay float32      // The factor for the old value in each frame.
	old   [4][]float32 // The values of the last frame.
}

// Succeed implements [avfilter.Successor].
func (l *lag) Succeed(previous avfilter.Filter) {
	l.old = previous.(*lag).old
}

// FilterFrame implements [avfilter.FrameFilter].
func (l *lag) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Edit(l.Context, frame, func(frame *avutil.Frame) {
		depth := frame.PixelFormat.Descriptor().Component[0].Depth
		l.each(frame, func(plane int) {
			switch {
			case depth <= 8:
				lagPlane[uint8](l, frame, plane)
			case depth <= 16:
				lagPlane[uint16](l, frame, plane)
			default:
				lagPlane[float32](l, frame, plane)
			}
		})
	})
}

// lagPlane changes a plane.
//
// Parameters:
//   - l: the filter.
//   - frame: the picture.
//   - plane: the index of the plane.
func lagPlane[T pixels.Value](l *lag, frame *avutil.Frame, plane int) {
	width, height := pixels.PlaneSize(frame, plane)
	if l.old[plane] == nil {
		l.old[plane] = make([]float32, width*height)
	}
	// The addition of a large number rounds the value to an integer.
	round := float32(1 << 23)
	if _, ok := any(T(0)).(float32); ok {
		round = 0
	}
	for y := range height {
		old := l.old[plane][y*width:][:width]
		row := pixels.PlaneRow[T](frame, plane, y, width)
		if l.Context.Disabled {
			for x, v := range row {
				old[x] = max(float32(v), old[x]*l.decay)
			}
			continue
		}
		for x, v := range row {
			result := max(float32(v), old[x]*l.decay)
			old[x], row[x] = result, T(float32(result+round)-round)
		}
	}
}

// amplify makes the difference between a frame and the mean value of the frames near it larger.
type amplify struct {
	planeFilter
	frameWindow
	radius               int // The number of frames before and after the frame.
	factor               float32
	threshold, tolerance float32 // The filter changes only the differences between these values.
	low, high            float32 // The largest decrease and the largest increase.
	full                 bool
}

// Succeed implements [avfilter.Successor].
func (a *amplify) Succeed(previous avfilter.Filter) {
	old := previous.(*amplify)
	a.frames, a.full = old.frames, old.full
}

// FilterFrame implements [avfilter.FrameFilter].
func (a *amplify) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	// FFmpeg makes no output for the frame that fills the window.
	ready := a.full
	if a.full = a.add(frame); !ready {
		return nil
	}
	link := a.Context.Outputs[0]
	center := a.frames[a.radius]
	if a.Context.Disabled {
		out := center.Share()
		out.PTS = a.frames[0].PTS
		return link.Push(out)
	}
	out, err := link.NewVideoFrame()
	if err != nil {
		return err
	}
	out.CopyProperties(a.frames[0])
	depth := out.PixelFormat.Descriptor().Component[0].Depth
	for plane, dst := range pixels.PlaneRows(out) {
		switch {
		case a.selected>>plane&1 == 0:
			dst.CopyFrom(pixels.PlaneRows(center)[plane])
		case depth <= 8:
			amplifyPlane[uint8, int32](a, dst, plane, 255)
		case depth <= 16:
			amplifyPlane[uint16, int32](a, dst, plane, float32(int(1)<<depth-1))
		default:
			amplifyPlane[float32, float32](a, dst, plane, 0)
		}
	}
	return link.Push(out)
}

// amplifyPlane calculates a plane.
//
// Parameters:
//   - a: the filter.
//   - dst: receives the plane.
//   - plane: the index of the plane.
//   - limit: the largest value. Floating-point values have no limit.
func amplifyPlane[T pixels.Value, S int32 | float32](a *amplify, dst pixels.RowSet, plane int, limit float32) {
	width := len(avutil.View[T](dst.Row(0)))
	sums := make([]S, width)
	scale, low, high := 1/float32(a.size), float32(S(a.low)), float32(S(a.high))
	for y := range dst.Height {
		clear(sums)
		for _, frame := range a.frames {
			for x, v := range pixels.PlaneRow[T](frame, plane, y, width) {
				sums[x] += S(v)
			}
		}
		out := avutil.View[T](dst.Row(y))
		for x, v := range pixels.PlaneRow[T](a.frames[a.radius], plane, y, width) {
			difference := float32(v) - float32(float32(sums[x])*scale)
			size := max(difference, -difference)
			if !(size < a.threshold && size > a.tolerance) {
				out[x] = v
				continue
			}
			change := min(size*a.factor, high)
			if difference < 0 {
				change = -min(size*a.factor, low)
			}
			result := float32(v) + change
			if limit > 0 {
				result = min(max(float32(math.RoundToEven(float64(result))), 0), limit)
			}
			out[x] = T(result)
		}
	}
}
