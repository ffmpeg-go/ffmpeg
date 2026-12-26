// Equal histograms for several pictures
// Copyright (c) 2017 Paul B Mahol
// Copyright (c) 2020 Paul B Mahol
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

// Ported to Go from libavfilter/vf_midequalizer.c and libavfilter/vf_tmidequalizer.c in FFmpeg 9.1.

package picture

import (
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	formats := withoutFormats(blurFormats, "yuv440p10", "yuv440p12")
	avfilter.Register(&avfilter.Descriptor{
		Name: "midequalizer", Description: "Apply Midway Equalization.", Options: []string{"planes"}, Timeline: avfilter.InternalTimeline,
		Inputs: []avfilter.Pad{{Name: "in0", Type: avutil.MediaVideo}, {Name: "in1", Type: avutil.MediaVideo}}, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &planeCombiner{
				FormatFilter: pixels.NewFormatFilter(c, formats), planes: o.Int("planes", 15, 0, 15), after: avfilter.ExtensionInfinity,
				options: avfilter.SyncOptions{RepeatLast: true}, anySize: true,
				whole: func(dst pixels.RowSet, inputs []pixels.RowSet, depth int) {
					equalizeTwo(dst, inputs[0], newCumulative(inputs[0], depth), newCumulative(inputs[1], depth))
				},
			}, nil
		},
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "tmidequalizer", Description: "Apply Temporal Midway Equalization.",
		Options: []string{"radius", "sigma", "planes"}, Timeline: avfilter.InternalTimeline, Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			radius := o.Int("radius", 5, 1, 127)
			e := &temporalEqualizer{
				planeFilter: planeFilter{pixels.NewFormatFilter(c, formats), o.Int("planes", 15, 0, 15)}, radius: radius, weights: make([]float32, radius),
			}
			e.size = 2*radius + 1
			sigma := float32(radius) * float32(o.Float("sigma", 0.5, 0, 1))
			for i := range e.weights {
				e.weights[i] = libm.Exp32(float32(-0.5 * float64((i+1)*(i+1)) / float64(sigma*sigma)))
			}
			return e, nil
		},
	})
}

// cumulative has the number of values in a plane that are not larger than each possible value.
type cumulative []int32

// newCumulative counts the values of a plane.
//
// Parameters:
//   - plane: the plane.
//   - depth: the number of bits in a value.
func newCumulative(plane pixels.RowSet, depth int) cumulative {
	counts := make(cumulative, 1<<depth)
	for y := range plane.Height {
		if depth > 8 {
			countValues(counts, avutil.View[uint16](plane.Row(y)))
		} else {
			countValues(counts, plane.Row(y))
		}
	}
	for i := range len(counts) - 1 {
		counts[i+1] += counts[i]
	}
	return counts
}

// advance returns the lowest value from start on that has a minimum of count values. If there is no such value, the result is
// the number of values.
//
// Parameters:
//   - start: the first value.
//   - count: the necessary number of values.
func (c cumulative) advance(start int, count int32) int {
	for start < len(c) && c[start] < count {
		start++
	}
	return start
}

// mapPlane replaces the values of a plane.
//
// Parameters:
//   - dst: receives the plane.
//   - src: the plane.
//   - table: the new value for each value.
func mapPlane(dst, src pixels.RowSet, table []uint16) {
	for y := range dst.Height {
		if len(table) > 256 {
			mapRow(avutil.View[uint16](dst.Row(y)), avutil.View[uint16](src.Row(y)), table)
		} else {
			mapRow(dst.Row(y), src.Row(y), table)
		}
	}
}

// mapRow replaces the values of a row.
//
// Parameters: refer to [mapPlane].
func mapRow[T uint8 | uint16](dst, src []T, table []uint16) {
	for x, v := range src[:len(dst)] {
		dst[x] = T(table[min(int(v), len(table)-1)])
	}
}

// equalizeTwo changes a plane. Its new histogram is in the middle between its old one and the histogram of another plane.
//
// Parameters:
//   - dst: receives the plane.
//   - src: the plane.
//   - own, other: the histograms.
func equalizeTwo(dst, src pixels.RowSet, own, other cumulative) {
	table := make([]uint16, len(own))
	j := 0
	for i, count := range own {
		j = other.advance(j, count)
		table[i] = uint16((i + j) / 2)
	}
	mapPlane(dst, src, table)
}

// temporalEqualizer moves the histogram of each frame nearer to the histograms of the frames before and after it.
type temporalEqualizer struct {
	planeFilter
	frameWindow
	radius     int             // The number of frames before and after the frame.
	weights    []float32       // The weights of the other frames.
	histograms [][4]cumulative // The histograms of the frames in the window.
	added      int             // The number of frames that the filter added at the end.
}

// addFrame adds a frame to the window.
//
// Parameters:
//   - frame: the frame.
//   - histograms: the histogram of each plane.
func (e *temporalEqualizer) addFrame(frame *avutil.Frame, histograms [4]cumulative) {
	if len(e.histograms) == e.size {
		copy(e.histograms, e.histograms[1:])
		e.histograms = e.histograms[:e.size-1]
	}
	e.histograms = append(e.histograms, histograms)
	e.add(frame)
}

// repeat adds a frame from the window again.
//
// Parameters:
//   - index: the position of the frame in the window.
func (e *temporalEqualizer) repeat(index int) {
	e.addFrame(e.frames[index].Share(), e.histograms[index])
}

// FilterFrame implements [avfilter.FrameFilter]. The first frame replaces the frames before it.
func (e *temporalEqualizer) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	var histograms [4]cumulative
	for i, plane := range pixels.PlaneRows(frame) {
		histograms[i] = newCumulative(plane, frame.PixelFormat.Descriptor().Component[0].Depth)
	}
	e.addFrame(frame, histograms)
	for len(e.frames) <= e.radius {
		e.repeat(0)
	}
	return e.send()
}

// RequestFrame implements [avfilter.Requester]. After the last frame, copies of it fill the window. If the window was never full, the
// first frame fills it.
func (e *temporalEqualizer) RequestFrame(*avfilter.Link) error {
	err := e.Context.Inputs[0].RequestFrame()
	if err != io.EOF || e.added >= e.radius || len(e.frames) == 0 {
		return err
	}
	if len(e.frames) == e.size {
		e.added++
		e.repeat(e.size - 1)
	} else {
		e.added = e.size - len(e.frames)
		for len(e.frames) < e.size {
			e.repeat(e.radius)
		}
	}
	return e.send()
}

// send changes the frame in the center of the window and sends it. It does nothing if the window is not full.
func (e *temporalEqualizer) send() error {
	if len(e.frames) < e.size {
		return nil
	}
	link, center := e.Context.Outputs[0], e.frames[e.radius]
	if e.Context.Disabled {
		return link.Push(center.Share())
	}
	return pixels.Draw(e.Context, center.Share(), func(out *avutil.Frame) {
		inputs := pixels.PlaneRows(center)
		for plane, dst := range pixels.PlaneRows(out) {
			if e.selected>>plane&1 != 0 {
				mapPlane(dst, inputs[plane], e.newTable(plane))
			} else {
				dst.CopyFrom(inputs[plane])
			}
		}
	})
}

// newTable calculates the new value for each value of a plane.
//
// Parameters:
//   - plane: the index of the plane.
func (e *temporalEqualizer) newTable(plane int) []uint16 {
	own := e.histograms[e.radius][plane]
	table := make([]uint16, len(own))
	equal := make([]int, e.size) // The value in each other frame that has the same rank.
	for v, count := range own {
		weight, sum := float32(1), float32(v)
		for i := range equal {
			if i == e.radius {
				continue
			}
			equal[i] = min(e.histograms[i][plane].advance(equal[i], count), len(own)-1)
			// As in FFmpeg, the first weight is for the oldest frame and for the first frame after the center.
			w := e.weights[i%(e.radius+1)]
			weight += w
			sum += float32(w * float32(equal[i]))
		}
		table[v] = uint16(math.RoundToEven(float64(sum / weight)))
	}
	return table
}
