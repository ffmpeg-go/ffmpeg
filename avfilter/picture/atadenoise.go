// removal of noise with the mean value of equal pixels in adjacent frames
// Copyright (c) 2015 Paul B Mahol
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

// Ported to Go from libavfilter/vf_atadenoise.c in FFmpeg 9.1.

package picture

import (
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "atadenoise", Description: "Apply an Adaptive Temporal Averaging Denoiser.",
		Options: []string{"0a", "0b", "1a", "1b", "2a", "2b", "3a", "3b", "s", "p", "a", "0s", "1s", "2s", "3s"},
		Inputs:  avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.InternalTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			a := &temporalMean{
				FormatFilter: pixels.NewFormatFilter(c, "gray gray9 gray10 gray12 gray14 gray16 yuv410p yuv411p yuv420p yuv422p yuv440p yuv444p yuvj420p "+
					"yuvj422p yuvj440p yuvj444p yuvj411p yuv420p9 yuv422p9 yuv444p9 yuv420p10 yuv422p10 yuv444p10 yuv440p10 yuv444p12 yuv422p12 yuv420p12 "+
					"yuv440p12 yuv444p14 yuv422p14 yuv420p14 yuv420p16 yuv422p16 yuv444p16 gbrp gbrp9 gbrp10 gbrp12 gbrp14 gbrp16 yuva420p yuva422p yuva444p "+
					"yuva444p9 yuva444p10 yuva444p12 yuva444p16 yuva422p9 yuva422p10 yuva422p12 yuva422p16 yuva420p9 yuva420p10 yuva420p16 gbrap gbrap10 gbrap12 gbrap16"),
				frameWindow: frameWindow{size: o.Int("s", 9, 5, 129) | 1},
				serial:      o.NamedInt("a", 0, 0, 1, map[string]int{"p": 0, "s": 1}) == 1,
				selected:    o.Int("p", 7, 0, 15),
			}
			for i := range a.planes {
				name := string(rune('0' + i))
				a.planes[i] = meanSettings{
					single: float32(o.Float(name+"a", 0.02, 0, 0.3)), total: float32(o.Float(name+"b", 0.04, 0, 5)),
					sigma: float32(o.Float(name+"s", math.MaxInt16, 0, math.MaxInt16)),
				}
			}
			return a, nil
		},
	})
}

// temporalMean replaces each pixel with the mean value of the pixels at the same position in the frames near it. It stops at the first frame that is
// too different.
type temporalMean struct {
	pixels.FormatFilter
	frameWindow
	serial   bool // The filter examines the older frames and the newer frames independently.
	selected int
	planes   [4]meanSettings
	pending  int // The number of frames that the filter sends at the end.
}

// meanSettings are the settings for a plane.
type meanSettings struct {
	single, total float32 // The largest difference to one frame, and the largest sum of the differences.
	sigma         float32 // The standard deviation of the weights. If it is the largest value, all weights are equal.
}

// meanSteps tells how to calculate the mean values of a row.
type meanSteps struct {
	steps         []meanStep
	single, total int32 // Refer to [meanSettings].
	serial        bool  // Refer to [temporalMean].
	equal         bool  // All weights are 1.
}

// meanStep adds the values of one frame.
type meanStep struct {
	row    []uint16
	weight float32
	side   int // 0 for an older frame, and 1 for a newer frame.
}

// newMeanSteps returns the steps for a plane. The steps have no rows.
//
// Parameters:
//   - t: the filter.
//   - plane: the index of the plane.
//   - depth: the number of bits in a value.
func newMeanSteps(t *temporalMean, plane, depth int) *meanSteps {
	settings, levels, radius := t.planes[plane], float32(int(1)<<depth), t.size/2
	// limit returns a limit as an integer. A negative number has no effect.
	limit := func(v float32) int32 {
		if v = float32(v*levels) - 1; int32(v) < 0 {
			return math.MaxInt32
		}
		return int32(v)
	}
	m := &meanSteps{
		steps: make([]meanStep, 2*radius), single: limit(settings.single), total: limit(settings.total), serial: t.serial, equal: settings.sigma == math.MaxInt16,
	}
	sigma := float32(radius) * settings.sigma
	for i := range radius {
		weight := float32(1)
		if !m.equal {
			weight = libm.Exp32(float32(-0.5 * float64((i+2)*(i+2)) / float64(float32(sigma*sigma))))
		}
		for side := range 2 {
			m.steps[m.index(i, side)] = meanStep{weight: weight, side: side}
		}
	}
	return m
}

// index returns the index of a step.
//
// Parameters:
//   - i: the distance from the frame to correct, minus one.
//   - side: refer to [meanStep].
func (m *meanSteps) index(i, side int) int {
	if m.serial {
		return side*len(m.steps)/2 + i
	}
	return 2*i + side
}

// FilterFrame implements [avfilter.FrameFilter].
func (t *temporalMean) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	if len(t.frames) == 0 { // The first frame replaces the frames before it.
		for range t.size / 2 {
			t.add(frame.Share())
		}
	}
	if len(t.frames) < t.size {
		t.add(frame)
		t.pending++
		return nil
	}
	link, center := t.Context.Outputs[0], t.frames[t.size/2]
	out := center.Share()
	if !t.Context.Disabled {
		out.Release()
		var err error
		if out, err = link.NewVideoFrame(); err != nil {
			return err
		}
		out.CopyProperties(center)
		t.draw(out)
	}
	t.add(frame)
	return link.Push(out)
}

// RequestFrame implements [avfilter.Requester]. At the end, the last frames replace the frames after them.
func (t *temporalMean) RequestFrame(*avfilter.Link) error {
	in := t.Context.Inputs[0]
	err := in.RequestFrame()
	if err != io.EOF || t.Context.Disabled || t.pending == 0 {
		return err
	}
	err = t.FilterFrame(in, t.frames[t.pending].Share())
	t.pending--
	return err
}

// draw calculates a frame.
//
// Parameters:
//   - out: receives the frame.
func (t *temporalMean) draw(out *avutil.Frame) {
	depth := out.PixelFormat.Descriptor().Component[0].Depth
	planes := make([][]pixels.RowSet, len(t.frames))
	for i, frame := range t.frames {
		planes[i] = pixels.PlaneRows(frame)
	}
	for plane, dst := range pixels.PlaneRows(out) {
		if t.selected>>plane&1 == 0 {
			dst.CopyFrom(planes[t.size/2][plane])
			continue
		}
		meanOfFrames(dst, planes, plane, newMeanSteps(t, plane, depth), depth > 8)
	}
}

// meanOfFrames calculates a plane.
//
// Parameters:
//   - dst: receives the plane.
//   - planes: the planes of each frame. The frame to correct is in the middle.
//   - plane: the index of the plane.
//   - m: the steps.
//   - wide: the values have 16 bits. If not, the function converts them.
func meanOfFrames(dst pixels.RowSet, planes [][]pixels.RowSet, plane int, m *meanSteps, wide bool) {
	middle := len(planes) / 2
	buffer := make([]uint16, (len(planes)+1)*dst.Width)
	part := func(i int) []uint16 { return buffer[i*dst.Width:][:dst.Width] }
	for y := range dst.Height {
		row := func(frame int) []uint16 {
			bytes := planes[frame][plane].Row(y)
			if wide {
				return avutil.View[uint16](bytes)
			}
			widen.Best(part(frame), bytes)
			return part(frame)
		}
		for i := range middle {
			m.steps[m.index(i, 0)].row = row(middle - 1 - i)
			m.steps[m.index(i, 1)].row = row(middle + 1 + i)
		}
		if wide {
			meanOfRows.Best(avutil.View[uint16](dst.Row(y)), row(middle), m)
			continue
		}
		result := part(len(planes))
		meanOfRows.Best(result, row(middle), m)
		narrow.Best(dst.Row(y), result)
	}
}

// meanOfRows is the function [meanOfRowsPlain]. It has a version with vectors.
var meanOfRows = kernel.New(meanOfRowsPlain)

// meanOfRowsPlain calculates a row.
//
// Parameters:
//   - dst: receives the row.
//   - row: the row in the frame to correct.
//   - m: the steps.
func meanOfRowsPlain(dst, row []uint16, m *meanSteps) {
	for x, v := range row {
		sum, total := float32(v), float32(1)
		var differences [2]int32 // The sum of the differences for each side.
		stopped := [2]bool{}
		for i := range m.steps {
			step := &m.steps[i]
			if stopped[step.side] {
				continue
			}
			other := step.row[x]
			difference := int32(max(v, other) - min(v, other))
			differences[step.side] += difference
			if difference > m.single || differences[step.side] > m.total {
				if !m.serial {
					break
				}
				stopped[step.side] = true
				continue
			}
			sum += float32(float32(other) * step.weight)
			total += step.weight
		}
		if m.equal { // FFmpeg rounds half of a number to the larger number.
			dst[x] = uint16((uint32(sum) + uint32(total)/2) / uint32(total))
		} else {
			dst[x] = uint16(math.RoundToEven(float64(float32(sum / total))))
		}
	}
}
