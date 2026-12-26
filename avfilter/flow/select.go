// filters that select frames
// Copyright (c) 2011 Stefano Sabatini
// Copyright (c) 2012 Stefano Sabatini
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

// Ported to Go from libavfilter/f_select.c, libavfilter/scene_sad.c and libavfilter/vf_framestep.c in FFmpeg 9.1.

package flow

import (
	"math"
	"strconv"
	"strings"

	"github.com/ffmpeg-go/ffmpeg/avfilter"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/avutil/eval"
	"github.com/ffmpeg-go/ffmpeg/internal/kernel"
)

func init() {
	for _, v := range []variant{
		{"select", "Select video frames to pass in output.", avfilter.VideoPads},
		{"aselect", "Select audio frames to pass in output.", avfilter.AudioPads},
	} {
		avfilter.Register(&avfilter.Descriptor{
			Name: v.name, Description: v.description,
			Options: []string{"expr", "outputs"}, Aliases: map[string]string{"e": "expr", "n": "outputs"},
			Inputs: v.pads, KeepsSamples: true, New: newSelect,
		})
	}
	avfilter.Register(&avfilter.Descriptor{
		Name: "framestep", Description: "Select one frame every N frames.", Options: []string{"step"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &frameStep{context: c, step: o.Int("step", 1, 1, math.MaxInt32)}, nil
		},
	})
}

// frameStep keeps the first frame of each group of frames.
type frameStep struct {
	context *avfilter.Context
	step    int
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (f *frameStep) ConfigureOutput(out *avfilter.Link) error {
	rate := f.context.Inputs[0].FrameRate
	out.FrameRate, _ = avutil.Reduce(int64(rate.Num), int64(rate.Den)*int64(f.step), math.MaxInt32)
	return nil
}

// AcceptsAllSizes tells the link that the size of the frames can change.
func (f *frameStep) AcceptsAllSizes() {}

// FilterFrame implements [avfilter.FrameFilter].
func (f *frameStep) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	if in.FramesOut%int64(f.step) != 0 {
		frame.Release()
		return nil
	}
	return f.context.Outputs[0].Push(frame)
}

// selectConstants has the names in the expression that never change. FFmpeg gives the value zero to the names for
// pictures of the type S.
var selectConstants = map[string]float64{
	"I": 1, "P": 2, "B": 3, "S": 0, "SI": 5, "SP": 6, "BI": 7,
	"PICT_TYPE_I": 1, "PICT_TYPE_P": 2, "PICT_TYPE_B": 3, "PICT_TYPE_S": 0, "PICT_TYPE_SI": 5, "PICT_TYPE_SP": 6, "PICT_TYPE_BI": 7,
	"PROGRESSIVE": 0, "TOPFIRST": 1, "BOTTOMFIRST": 2,
}

// The variables of the expression. The order must be the same as in selectNames.
const (
	selectTimeBase = iota
	selectPTS
	selectStartPTS
	selectPrevPTS
	selectPrevSelectedPTS
	selectT
	selectStartT
	selectPrevT
	selectPrevSelectedT
	selectPicture
	selectInterlace
	selectConsumed
	selectSamples
	selectRate
	selectN
	selectSelectedN
	selectPrevSelectedN
	selectKey
	selectScene
	selectConcat
	selectHeight
	selectWidth
	selectView
	selectVariables
)

var selectNames = strings.Fields("TB pts start_pts prev_pts prev_selected_pts t start_t prev_t prev_selected_t pict_type " +
	"interlace_type consumed_samples_n samples_n sample_rate n selected_n prev_selected_n key scene concatdec_select ih iw view")

// pictureTypes gives the number of each picture type in an expression.
var pictureTypes = map[avutil.PictureType]float64{
	avutil.PictureI: 1, avutil.PictureP: 2, avutil.PictureB: 3, avutil.PictureS: 4,
	avutil.PictureSI: 5, avutil.PictureSP: 6, avutil.PictureBI: 7,
}

// selector sends each frame to the output that an expression selects.
type selector struct {
	context    *avfilter.Context
	expression *eval.Expression
	values     []float64
	scene      *sceneDetector // It is nil if the expression does not use the scene score.
}

// newSelect makes the filters select and aselect.
func newSelect(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	s := &selector{context: c}
	text := o.String("expr", "1")
	media := c.Type.Inputs[0].Type
	c.SetOutputs(avfilter.NumberedPads("output", media, o.Int("outputs", 1, 1, 1<<15)))
	if strings.Contains(text, "scene") {
		if media == avutil.MediaAudio {
			return nil, avutil.ErrUnsupported
		}
		s.scene = &sceneDetector{}
	}
	names := selectNames
	s.values = make([]float64, selectVariables, int(selectVariables)+len(selectConstants))
	for name, v := range selectConstants {
		names = append(names[:len(names):len(names)], name)
		s.values = append(s.values, v)
	}
	var err error
	s.expression, err = eval.Parse(text, names)
	return s, err
}

// Negotiate implements [avfilter.Negotiator].
func (s *selector) Negotiate() error {
	if s.scene != nil {
		s.context.SetCommon(avfilter.Formats{PixelFormats: avfilter.NewList(avfilter.PixelFormatsByName(
			"rgb24 bgr24 rgba abgr bgra gray yuv420p yuvj420p yuv422p yuvj422p yuv420p10")...)})
	}
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (s *selector) ConfigureInput(in *avfilter.Link) error {
	v := s.values
	for i := range selectVariables {
		v[i] = math.NaN()
	}
	v[selectN], v[selectSelectedN], v[selectTimeBase] = 0, 0, in.TimeBase.Float()
	if in.Type == avutil.MediaAudio {
		v[selectRate] = float64(in.SampleRate)
	}
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer]. The graph copies all properties from the input.
func (s *selector) ConfigureOutput(*avfilter.Link) error { return nil }

// AcceptsAllSizes tells the link that the size of the frames can change.
func (s *selector) AcceptsAllSizes() {}

// Close implements [avfilter.Closer].
func (s *selector) Close() {
	if s.scene != nil {
		s.scene.Close()
	}
}

// Activate implements [avfilter.Activator].
func (s *selector) Activate() error {
	c := s.context
	return c.Route(func(frame *avutil.Frame) (output int, err error) {
		result, err := s.examine(c.Inputs[0], frame)
		if result == 0 {
			return -1, err
		}
		if math.IsNaN(result) || result < 0 {
			return 0, err
		}
		return int(math.Ceil(min(result, float64(len(c.Outputs))))) - 1, err
	})
}

// examine calculates the expression for a frame.
//
// Parameters:
//   - in: the input.
//   - frame: the frame.
func (s *selector) examine(in *avfilter.Link, frame *avutil.Frame) (float64, error) {
	v := s.values
	pts, t := number(frame.PTS), in.PTSSeconds(frame.PTS)
	if math.IsNaN(v[selectStartPTS]) {
		v[selectStartPTS] = pts
	}
	if math.IsNaN(v[selectStartT]) {
		v[selectStartT] = t
	}
	v[selectN], v[selectPTS], v[selectT] = float64(in.FramesOut-1), pts, t
	v[selectKey] = truth(frame.Key)
	v[selectConcat] = concatSelect(&frame.Metadata, avutil.RescaleTime(frame.PTS, in.TimeBase, avutil.Microseconds))
	if in.Type == avutil.MediaAudio {
		v[selectSamples] = float64(frame.Samples)
	} else {
		v[selectHeight], v[selectWidth] = float64(frame.Height), float64(frame.Width)
		v[selectInterlace] = 0
		if frame.Interlaced {
			v[selectInterlace] = 2 - truth(frame.TopFieldFirst)
		}
		v[selectPicture] = pictureTypes[frame.Picture]
		if s.scene != nil {
			score, err := s.scene.score(frame)
			if err != nil {
				return 0, err
			}
			v[selectScene] = score
			frame.Metadata.Set("lavfi.scene_score", strconv.FormatFloat(score, 'f', 6, 64))
		}
	}
	result := s.expression.Eval(v)
	if result != 0 {
		v[selectPrevSelectedN], v[selectPrevSelectedPTS], v[selectPrevSelectedT] = v[selectN], pts, t
		v[selectSelectedN]++
		v[selectConsumed] += v[selectSamples] // In FFmpeg the start value is not a number. Thus the sum is never a number.
	}
	v[selectPrevPTS], v[selectPrevT] = pts, t
	return result, nil
}

// truth converts a condition to the numbers 1 and 0.
func truth(v bool) float64 {
	if v {
		return 1
	}
	return 0
}

// concatSelect tells if a frame is in the interval that the demuxer concat selected. The result is -1 if the frame is in
// the interval, and 0 if it is not. If there is no interval, the result is not a number.
//
// Parameters:
//   - metadata: the metadata of the frame.
//   - pts: the time of the frame in microseconds.
func concatSelect(metadata *avutil.Dict, pts int64) float64 {
	text, ok := metadata.Get("lavf.concatdec.start_time")
	if !ok {
		return math.NaN()
	}
	start, _ := strconv.ParseInt(text, 10, 64)
	if text, ok = metadata.Get("lavf.concatdec.duration"); ok {
		if duration, _ := strconv.ParseInt(text, 10, 64); pts >= start+duration {
			return 0
		}
	}
	return -truth(pts >= start)
}

// sceneDetector compares each frame with the previous frame.
type sceneDetector struct {
	previous   *avutil.Frame
	difference float64 // The mean difference between the two frames before.
}

// Close releases the frame.
func (s *sceneDetector) Close() {
	if s.previous != nil {
		s.previous.Release()
	}
	s.previous = nil
}

// score returns a number from 0 to 1. A large number shows that the frame starts a new scene.
//
// Parameters:
//   - frame: the frame.
func (s *sceneDetector) score(frame *avutil.Frame) (result float64, err error) {
	d := frame.PixelFormat.Descriptor()
	if last := s.previous; last != nil && last.Width == frame.Width && last.Height == frame.Height {
		sizes, err := avutil.ImageLinesizes(frame.PixelFormat, frame.Width)
		if err != nil {
			return 0, err
		}
		planes := d.Planes()
		if d.Flags&avutil.PixelRGB == 0 {
			planes = 1 // Only luma is important.
		}
		depth := d.Component[0].Depth
		sum, count := uint64(0), 0
		for p := range planes {
			height := d.PlaneHeight(p, frame.Height)
			for y := range height {
				a, b := last.Data[p][y*last.Linesize[p]:][:sizes[p]], frame.Data[p][y*frame.Linesize[p]:][:sizes[p]]
				if depth > 8 {
					sum += sumDifferences(avutil.View[uint16](a), avutil.View[uint16](b))
				} else {
					sum += sumByteDifferences.Best(a, b)
				}
			}
			count += sizes[p] / ((depth + 7) / 8) * height
		}
		mean := float64(sum) / float64(count) / float64(int(1)<<(depth-8))
		change := math.Abs(mean - s.difference)
		result = float64(min(max(float32(min(mean, change)/100), 0), 1))
		s.difference = mean
	}
	s.Close()
	s.previous = frame.Share()
	return result, nil
}

// sumByteDifferences is the function [sumDifferences] for bytes.
var sumByteDifferences = kernel.New(sumDifferences[uint8])

// sumDifferences adds the absolute differences between two rows.
//
// Parameters:
//   - a, b: the rows. Their lengths must be equal.
func sumDifferences[T uint8 | uint16](a, b []T) (sum uint64) {
	b = b[:len(a)]
	for i, v := range a {
		sum += uint64(max(v, b[i]) - min(v, b[i]))
	}
	return sum
}
