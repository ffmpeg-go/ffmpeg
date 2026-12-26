// filters that mix frames
// Copyright (c) 2017 Paul B Mahol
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

// Ported to Go from libavfilter/vf_mix.c in FFmpeg 9.1.

package picture

import (
	"fmt"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "mix", Description: "Mix video inputs.", Timeline: avfilter.InternalTimeline,
		Commands: avfilter.Except("inputs", "duration"),
		Options:  []string{"inputs", "weights", "scale", "planes", "duration"}, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			count := o.Int("inputs", 2, 2, math.MaxInt16)
			c.SetInputs(avfilter.NumberedPads("input", avutil.MediaVideo, count))
			mixer, err := newFrameMixer(c, o, count, "1 1")
			return &mixInputs{frameMixer: mixer, duration: avutil.Choice(o, "duration", mixLongest, map[string]mixDuration{
				"longest": mixLongest, "shortest": mixShortest, "first": mixFirst, "0": mixLongest, "1": mixShortest, "2": mixFirst,
			})}, err
		},
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "tmix", Description: "Mix successive video frames.", Timeline: avfilter.InternalTimeline,
		Commands: avfilter.Except("frames"),
		Options:  []string{"frames", "weights", "scale", "planes"}, Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			count := o.Int("frames", 3, 1, 1024)
			mixer, err := newFrameMixer(c, o, count, "1 1 1")
			return &mixFrames{frameMixer: mixer}, err
		},
	})
}

// frameMixer calculates the weighted sum of several frames.
type frameMixer struct {
	pixels.AnyFormat
	weights []float32
	equal   bool    // The result is the mean value of the frames.
	factor  float32 // The factor for the sum.
	planes  int     // The planes to change. Each plane has one bit.
	sums    []float32
}

// newFrameMixer reads the options that the two filters have in common.
//
// Parameters:
//   - c: the filter.
//   - o: the options.
//   - count: the number of frames to mix.
//   - weights: the default value of the option weights.
func newFrameMixer(c *avfilter.Context, o *avutil.Options, count int, weights string) (frameMixer, error) {
	m := frameMixer{
		AnyFormat: pixels.NewAnyFormat(c, avutil.PixelBitstream|avutil.PixelHardware|avutil.PixelPalette|avutil.PixelBigEndian),
		weights:   make([]float32, count), equal: true, planes: o.Int("planes", 15, 0, 15),
	}
	texts := strings.FieldsFunc(o.String("weights", weights), func(r rune) bool { return r == ' ' || r == '|' })
	sum := float32(0)
	for i := range m.weights {
		if i < len(texts) {
			weight, rest := eval.ScanFloat(texts[i])
			if rest == texts[i] {
				return m, fmt.Errorf("the weight %q is not a number", texts[i])
			}
			m.weights[i] = float32(weight)
		} else if i > 0 { // The last weight is also for the other frames.
			m.weights[i] = m.weights[i-1]
		}
		m.equal = m.equal && m.weights[i] == m.weights[0]
		sum += m.weights[i]
	}
	m.factor = 1 / sum
	if scale := float32(o.Float("scale", 0, 0, math.MaxInt16)); scale != 0 {
		m.equal = m.equal && scale == m.factor
		m.factor = scale
	}
	return m, nil
}

// mix calculates a frame.
//
// Parameters:
//   - out: receives the pixels.
//   - frames: the frames to mix. Their number is the number of weights.
func (m *frameMixer) mix(out *avutil.Frame, frames []*avutil.Frame) {
	depth := out.PixelFormat.Descriptor().Component[0].Depth
	planes := make([][]pixels.RowSet, len(frames))
	for i, frame := range frames {
		planes[i] = pixels.PlaneRows(frame)
	}
	rows := make([][]byte, len(frames))
	for plane, dst := range pixels.PlaneRows(out) {
		if m.planes>>plane&1 == 0 {
			dst.CopyFrom(planes[0][plane])
			continue
		}
		for y := range dst.Height {
			for i := range rows {
				rows[i] = planes[i][plane].Row(y)
			}
			switch {
			case depth <= 8:
				mixRows[uint8](m, dst.Row(y), rows, 255)
			case depth <= 16:
				mixRows[uint16](m, dst.Row(y), rows, float64(int(1)<<depth-1))
			default:
				mixRows[float32](m, dst.Row(y), rows, 0)
			}
		}
	}
}

// mixRows calculates a row.
//
// Parameters:
//   - m: the mixer.
//   - dst: receives the row.
//   - rows: the row of each frame.
//   - limit: the largest value. Floating-point values have no limit.
func mixRows[T pixels.Value](m *frameMixer, dst []byte, rows [][]byte, limit float64) {
	out := avutil.View[T](dst)
	if len(m.sums) < len(out) {
		m.sums = make([]float32, len(out))
	}
	sums := m.sums[:len(out)]
	clear(sums)
	for i, row := range rows {
		weight, values := m.weights[i], avutil.View[T](row)[:len(sums)]
		for x, v := range values {
			sums[x] += float32(float32(v) * weight)
		}
	}
	if floats, ok := any(out).([]float32); ok {
		for x, sum := range sums {
			floats[x] = sum * m.factor
		}
		return
	}
	for x, sum := range sums {
		out[x] = T(min(max(math.RoundToEven(float64(sum*m.factor)), 0), limit))
	}
}

// mixDuration tells when the filter mix stops.
type mixDuration int

const (
	mixLongest  mixDuration = iota // At the end of the longest input.
	mixShortest                    // At the end of the shortest input.
	mixFirst                       // At the end of the first input.
)

// mixInputs mixes the frames of several inputs.
type mixInputs struct {
	frameMixer
	avfilter.Synchronizer
	duration mixDuration
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (m *mixInputs) ConfigureOutput(out *avfilter.Link) error {
	if err := checkSizes(m.Context); err != nil {
		return err
	}
	inputs := make([]avfilter.SyncInput, len(m.weights))
	for i := range inputs {
		inputs[i] = avfilter.SyncInput{Level: 1, Before: avfilter.ExtensionStop, After: avfilter.ExtensionInfinity}
		if m.duration == mixShortest || m.duration == mixFirst && i == 0 {
			inputs[i].After = avfilter.ExtensionStop
		}
	}
	err := m.Start(m.Context, avfilter.SyncOptions{RepeatLast: true}, m.makeFrame, inputs...)
	out.TimeBase = m.TimeBase
	return err
}

// makeFrame sends one picture to the output.
func (m *mixInputs) makeFrame() error {
	link := m.Context.Outputs[0]
	pts := avutil.RescaleTime(m.PTS, m.TimeBase, link.TimeBase)
	if m.Context.Disabled {
		out := m.Take(0)
		out.PTS = pts
		return link.Push(out)
	}
	out, err := link.NewVideoFrame()
	if err != nil {
		return err
	}
	frames := make([]*avutil.Frame, len(m.weights))
	for i := range frames {
		frames[i] = m.Current(i)
	}
	out.CopyProperties(frames[0])
	out.PTS, out.Duration = pts, 0
	m.mix(out, frames)
	return link.Push(out)
}

// mixFrames mixes each frame with the frames before it.
type mixFrames struct {
	frameMixer
	frames []*avutil.Frame // The last frames, from the oldest one to the newest one.
	means  []any           // For each plane, the type runningMean calculates the mean value of the frames.
}

// Succeed implements [avfilter.Successor].
func (m *mixFrames) Succeed(previous avfilter.Filter) {
	m.frames = previous.(*mixFrames).frames
}

// Close implements [avfilter.Closer].
func (m *mixFrames) Close() {
	for _, frame := range m.frames {
		frame.Release()
	}
	m.frames = nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (m *mixFrames) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	link := m.Context.Outputs[0]
	count := len(m.weights)
	if count == 1 {
		return link.Push(frame)
	}
	if m.frames == nil {
		m.frames = append(m.frames, frame) // The first frame is also in the position of the frames before it.
		for len(m.frames) < count {
			m.frames = append(m.frames, frame.Share())
		}
	} else {
		m.frames[0].Release()
		copy(m.frames, m.frames[1:])
		m.frames[count-1] = frame
	}
	if m.Context.Disabled {
		clear(m.means) // The sums do not have this frame.
		return link.Push(m.frames[0].Share())
	}
	out, err := link.NewVideoFrame()
	if err != nil {
		return err
	}
	out.CopyProperties(frame)
	if m.equal {
		m.average(out)
	} else {
		m.mix(out, m.frames)
	}
	return link.Push(out)
}

// average calculates the mean value of the frames.
//
// Parameters:
//   - out: receives the pixels.
func (m *mixFrames) average(out *avutil.Frame) {
	planes := pixels.PlaneRows(out)
	if m.means == nil {
		m.means = make([]any, len(planes))
	}
	depth := out.PixelFormat.Descriptor().Component[0].Depth
	for plane, dst := range planes {
		switch {
		case m.planes>>plane&1 == 0:
			dst.CopyFrom(pixels.PlaneRows(m.frames[0])[plane])
		case depth <= 8:
			averagePlane[uint8, uint32](m, dst, plane)
		case depth <= 16:
			averagePlane[uint16, uint32](m, dst, plane)
		default:
			averagePlane[float32, float32](m, dst, plane)
		}
	}
}

// averagePlane calculates the mean values of a plane. It keeps the sums of all frames except the oldest one. Thus the time for a frame does
// not increase with the number of frames to mix.
//
// Parameters:
//   - m: the filter.
//   - dst: receives the plane.
//   - plane: the index of the plane.
func averagePlane[T pixels.Value, S uint32 | float32](m *mixFrames, dst pixels.RowSet, plane int) {
	count := len(m.frames)
	width := len(avutil.View[T](dst.Row(0)))
	sums, ok := m.means[plane].([]S)
	if !ok {
		sums = make([]S, width*dst.Height)
		m.means[plane] = sums
		for _, frame := range m.frames[:count-1] {
			for y := range dst.Height {
				row := sums[y*width:][:width]
				for x, v := range pixels.PlaneRow[T](frame, plane, y, width) {
					row[x] += S(v)
				}
			}
		}
	}
	rounding, divisor := S(count/2), S(count)
	if _, float := any(rounding).(float32); float {
		rounding = 0
	}
	for y := range dst.Height {
		out, row := avutil.View[T](dst.Row(y))[:width], sums[y*width:][:width]
		oldest, newest := pixels.PlaneRow[T](m.frames[0], plane, y, width), pixels.PlaneRow[T](m.frames[count-1], plane, y, width)
		for x, sum := range row {
			sum += S(newest[x])
			out[x] = T((sum + rounding) / divisor)
			row[x] = sum - S(oldest[x])
		}
	}
}
