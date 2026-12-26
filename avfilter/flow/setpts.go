// video presentation timestamp (PTS) modification filter
// Copyright (c) 2010 Stefano Sabatini
// Copyright (c) 2008 Victor Paesa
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

// Ported to Go from libavfilter/setpts.c and libavfilter/settb.c in FFmpeg 9.1.

package flow

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
)

func init() {
	for _, v := range []variant{
		{"setpts", "Set PTS for the output video frame.", avfilter.VideoPads},
		{"asetpts", "Set PTS for the output audio frame.", avfilter.AudioPads},
	} {
		options := []string{"expr"}
		if v.name == "setpts" {
			options = append(options, "strip_fps")
		}
		avfilter.Register(&avfilter.Descriptor{
			Name: v.name, Description: v.description, Options: options, Inputs: v.pads, Outputs: v.pads,
			Commands:     avfilter.Only("expr"),
			KeepsSamples: true, New: newSetPTS,
		})
	}
	for _, v := range []variant{
		{"settb", "Set timebase for the video output link.", avfilter.VideoPads},
		{"asettb", "Set timebase for the audio output link.", avfilter.AudioPads},
	} {
		avfilter.Register(&avfilter.Descriptor{
			Name: v.name, Description: v.description, Options: []string{"expr"}, Aliases: map[string]string{"tb": "expr"},
			Inputs: v.pads, Outputs: v.pads, KeepsSamples: true,
			New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
				return &setTimeBase{context: c, text: o.String("expr", "intb")}, nil
			},
		})
	}
}

// The constants of setpts. The order must be the same as in setPTSNames.
const (
	ptsFrameRate = iota
	ptsInterlaced
	ptsN
	ptsConsumedSamples
	ptsSamples
	ptsPreviousInput
	ptsPreviousInputTime
	ptsPreviousOutput
	ptsPreviousOutputTime
	ptsPTS
	ptsSampleRate
	ptsStart
	ptsStartTime
	ptsT
	ptsTimeBase
	ptsClock
	ptsClockStart
	ptsS
	ptsSR
	ptsFR
	ptsChange
)

var setPTSNames = strings.Fields("FRAME_RATE INTERLACED N NB_CONSUMED_SAMPLES NB_SAMPLES PREV_INPTS PREV_INT " +
	"PREV_OUTPTS PREV_OUTT PTS SAMPLE_RATE STARTPTS STARTT T TB RTCTIME RTCSTART S SR FR T_CHANGE")

// setPTS calculates the time of each frame with an expression.
type setPTS struct {
	allSizes
	context    *avfilter.Context
	expression *eval.Expression
	values     []float64
	stripRate  bool
}

// newSetPTS makes the filters setpts and asetpts.
func newSetPTS(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	e, err := eval.Parse(o.String("expr", "PTS"), setPTSNames)
	s := &setPTS{context: c, expression: e, values: make([]float64, len(setPTSNames))}
	if c.Type.Name == "setpts" {
		s.stripRate = o.Bool("strip_fps", false)
	}
	for _, i := range []int{ptsPreviousInput, ptsPreviousInputTime, ptsPreviousOutput, ptsPreviousOutputTime, ptsStart,
		ptsStartTime, ptsChange} {
		s.values[i] = math.NaN()
	}
	return s, err
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (s *setPTS) ConfigureInput(in *avfilter.Link) error {
	rate, sampleRate := math.NaN(), math.NaN()
	if in.FrameRate.Num != 0 && in.FrameRate.Den != 0 {
		rate = in.FrameRate.Float()
	}
	if in.Type == avutil.MediaAudio {
		sampleRate = float64(in.SampleRate)
	}
	v := s.values
	v[ptsTimeBase], v[ptsClockStart] = in.TimeBase.Float(), float64(time.Now().UnixMicro())
	v[ptsFrameRate], v[ptsFR], v[ptsSampleRate], v[ptsSR] = rate, rate, sampleRate, sampleRate
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (s *setPTS) ConfigureOutput(out *avfilter.Link) error {
	if s.stripRate {
		out.FrameRate = avutil.Rational{Num: 1, Den: 0}
	}
	return nil
}

// number converts a time to the value of a constant.
func number(pts int64) float64 {
	if pts == avutil.NoTimestamp {
		return math.NaN()
	}
	return float64(pts)
}

// timestamp converts the result of an expression to a time.
func timestamp(v float64) int64 {
	if v >= math.MinInt64 && v < math.MaxInt64 {
		return int64(v)
	}
	return avutil.NoTimestamp
}

// calculate returns the new time.
//
// Parameters:
//   - pts: the old time.
func (s *setPTS) calculate(pts int64) int64 {
	seconds, v := s.context.Inputs[0].PTSSeconds(pts), s.values
	if math.IsNaN(v[ptsStart]) {
		v[ptsStart], v[ptsStartTime] = number(pts), seconds
	}
	if math.IsNaN(v[ptsChange]) {
		v[ptsChange] = seconds
	}
	v[ptsPTS], v[ptsT], v[ptsClock] = number(pts), seconds, float64(time.Now().UnixMicro())
	return timestamp(s.expression.Eval(v))
}

// Succeed implements [avfilter.Successor].
func (s *setPTS) Succeed(previous avfilter.Filter) {
	copy(s.values, previous.(*setPTS).values)
	s.values[ptsChange] = math.NaN()
}

// Activate implements [avfilter.Activator].
func (s *setPTS) Activate() error {
	in, v := s.context.Inputs[0], s.values
	return s.context.Step(func(frame *avutil.Frame) (*avutil.Frame, error) {
		v[ptsInterlaced] = 0
		if frame.Interlaced {
			v[ptsInterlaced] = 1
		}
		step := 1.0
		if in.Type == avutil.MediaAudio {
			step = float64(frame.Samples)
			v[ptsS], v[ptsSamples] = step, step
		}
		old := frame.PTS
		frame.PTS = s.calculate(old)
		if s.stripRate {
			frame.Duration = 0
		}
		v[ptsN] += step
		if in.Type == avutil.MediaAudio {
			v[ptsConsumedSamples] += step
		}
		v[ptsPreviousInput], v[ptsPreviousInputTime] = number(old), in.PTSSeconds(old)
		v[ptsPreviousOutput], v[ptsPreviousOutputTime] = number(frame.PTS), in.PTSSeconds(frame.PTS)
		return frame, nil
	}, s.calculate)
}

// setTimeBase changes the time base.
type setTimeBase struct {
	allSizes
	context *avfilter.Context
	text    string
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (s *setTimeBase) ConfigureOutput(out *avfilter.Link) error {
	in := s.context.Inputs[0]
	v, err := eval.Calculate(s.text, []string{"AVTB", "intb", "sr"},
		[]float64{avutil.Microseconds.Float(), in.TimeBase.Float(), float64(in.SampleRate)})
	if err != nil {
		return err
	}
	out.TimeBase = avutil.FromFloat(v, math.MaxInt32)
	if out.TimeBase.Num <= 0 || out.TimeBase.Den <= 0 {
		return fmt.Errorf("the time base %s is not positive", out.TimeBase)
	}
	return nil
}

// Activate implements [avfilter.Activator].
func (s *setTimeBase) Activate() error {
	from, to := s.context.Inputs[0].TimeBase, s.context.Outputs[0].TimeBase
	return s.context.Step(func(frame *avutil.Frame) (*avutil.Frame, error) {
		frame.PTS = avutil.RescaleTime(frame.PTS, from, to)
		frame.Duration = avutil.RescaleTime(frame.Duration, from, to)
		return frame, nil
	}, func(pts int64) int64 { return avutil.RescaleTime(pts, from, to) })
}
