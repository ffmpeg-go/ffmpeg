// Spatial and temporal information
// Copyright (c) 2021 Boris Baracaldo
// Copyright (c) 2022 Thilo Borgmann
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

// Ported to Go from libavfilter/vf_siti.c in FFmpeg 9.1.

package picture

import (
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "siti", Description: "Calculate spatial information (SI) and temporal information (TI).",
		Options: []string{"print_summary"}, Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &siti{
				FormatFilter: pixels.NewFormatFilter(c, "yuv420p yuv422p yuvj420p yuvj422p yuv420p10 yuv422p10"),
				summary:      o.Bool("print_summary", false),
			}, nil
		},
	})
}

// siti measures the quantity of details in the picture (SI) and the quantity of motion (TI), as ITU-T P.910 specifies.
type siti struct {
	pixels.FormatFilter
	summary bool

	luma, previous    []uint16 // The luma of this picture and of the previous one, in full range.
	gradients, motion []float32
	frames            int
	spatial, temporal sitiTotals
}

// sitiTotals contains the statistics of a measurement.
type sitiTotals struct{ sum, low, high float32 }

// add adds the measurement of a frame.
//
// Parameters:
//   - v: the measurement.
//   - first: this is the first frame.
func (e *sitiTotals) add(v float32, first bool) {
	e.sum += v
	e.high = max(e.high, v)
	if first {
		e.low = v
	}
	e.low = min(e.low, v)
}

// describe returns the statistics as text.
//
// Parameters:
//   - frames: the number of frames.
func (e *sitiTotals) describe(frames int) string {
	return avutil.Format("Average: %f\nMax: %f\nMin: %f\n", e.sum/float32(frames), e.high, e.low)
}

// Close implements [avfilter.Closer].
func (s *siti) Close() {
	if !s.summary {
		return
	}
	text := avutil.Format("SITI Summary:\nTotal frames: %d\n\n", s.frames) +
		"Spatial Information:\n" + s.spatial.describe(s.frames) + "\nTemporal Information:\n" + s.temporal.describe(s.frames)
	s.Context.Log("%s", strings.TrimSuffix(text, "\n"))
}

// FilterFrame implements [avfilter.FrameFilter].
func (s *siti) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	s.frames++
	s.luma, s.previous = s.previous, s.luma
	if frame.PixelFormat.Descriptor().Component[0].Depth > 8 {
		s.luma = fullRange[uint16](s.luma[:0], frame)
	} else {
		s.luma = fullRange[uint8](s.luma[:0], frame)
	}
	s.gradients = appendGradients(s.gradients[:0], s.luma, frame.Width, frame.Height)
	s.motion = s.motion[:0]
	for i, v := range s.luma {
		difference := 0
		if s.frames > 1 {
			difference = int(v) - int(s.previous[i])
		}
		s.motion = append(s.motion, float32(difference))
	}
	spatial, temporal := deviation(s.gradients), deviation(s.motion)
	s.spatial.add(spatial, s.frames == 1)
	s.temporal.add(temporal, s.frames == 1)
	frame.Metadata.Set("lavfi.siti.si", avutil.Format("%0.2f", spatial))
	frame.Metadata.Set("lavfi.siti.ti", avutil.Format("%0.2f", temporal))
	return s.Context.Outputs[0].Push(frame)
}

// fullRange adds the luma of a picture in full range to a list.
//
// Parameters:
//   - luma: the list.
//   - frame: the picture.
func fullRange[T uint8 | uint16](luma []uint16, frame *avutil.Frame) []uint16 {
	full := frame.Color.Range == avutil.RangeFull || frame.Color.Range == avutil.RangeUnknown && frame.PixelFormat.Descriptor().ForcedFullRange()
	unit := 1 << (frame.PixelFormat.Descriptor().Component[0].Depth - 8)
	table := make([]uint16, 256*unit)
	for v := range table {
		if table[v] = uint16(v); !full {
			table[v] = uint16((256*unit - 1) * min(max(v-16*unit, 0), 219*unit) / (219 * unit))
		}
	}
	for y := range frame.Height {
		for _, v := range pixels.PlaneRow[T](frame, 0, y, frame.Width) {
			luma = append(luma, table[min(int(v), len(table)-1)])
		}
	}
	return luma
}

// appendGradients adds the lengths of the gradients to a list. It uses the Sobel operator.
//
// Parameters:
//   - gradients: the list.
//   - luma: the values of the picture.
//   - width, height: the size of the picture.
func appendGradients(gradients []float32, luma []uint16, width, height int) []float32 {
	for y := range height - 2 {
		above, center, below := luma[y*width:][:width], luma[(y+1)*width:][:width], luma[(y+2)*width:][:width]
		for x := range width - 2 {
			a, b, c := above[x:][:3], center[x:][:3], below[x:][:3]
			across := int(a[0]) - int(a[2]) + 2*(int(b[0])-int(b[2])) + int(c[0]) - int(c[2])
			down := int(a[0]) + 2*int(a[1]) + int(a[2]) - int(c[0]) - 2*int(c[1]) - int(c[2])
			gradients = append(gradients, float32(math.Sqrt(float64(across*across+down*down))))
		}
	}
	return gradients
}

// deviation returns the standard deviation of numbers.
//
// Parameters:
//   - values: the numbers.
func deviation(values []float32) float32 {
	mean, sum := 0.0, 0.0
	for _, v := range values {
		mean += float64(v)
	}
	mean /= float64(len(values))
	for _, v := range values {
		difference := float32(float64(v) - mean)
		sum += float64(difference * difference)
	}
	return float32(math.Sqrt(sum / float64(len(values))))
}
