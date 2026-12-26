// division of a stream into parts that follow each other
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

// Ported to Go from libavfilter/f_segment.c in FFmpeg 9.1.

package flow

import (
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	for _, v := range []struct {
		variant
		unit string // The name of the option with the numbers of frames or samples.
	}{
		{variant{"segment", "Segment video stream.", avfilter.VideoPads}, "frames"},
		{variant{"asegment", "Segment audio stream.", avfilter.AudioPads}, "samples"},
	} {
		avfilter.Register(&avfilter.Descriptor{
			Name: v.name, Description: v.description, Options: []string{"timestamps", v.unit}, Inputs: v.pads, KeepsSamples: true,
			New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
				times, counts := o.String("timestamps", ""), o.String(v.unit, "")
				s := &segment{context: c, usesTimes: times != ""}
				var err error
				switch {
				case times != "" && counts != "":
					return nil, fmt.Errorf("the options timestamps and %s are not possible together", v.unit)
				case times != "":
					s.points, err = parsePoints(times, avutil.ParseDuration)
				case counts != "":
					s.points, err = parsePoints(counts, func(text string) (int64, error) { return strconv.ParseInt(text, 10, 64) })
				default:
					return nil, fmt.Errorf("the option timestamps or the option %s is necessary", v.unit)
				}
				c.SetOutputs(avfilter.NumberedPads("output", v.pads[0].Type, len(s.points)))
				return s, err
			},
		})
	}
}

// parsePoints reads the points that divide a stream. The result has a last point that no stream gets to.
//
// Parameters:
//   - text: the points, with the character "|" between them. A point that starts with "+" is relative to the number of the
//     point before it.
//   - parse: reads one point.
func parsePoints(text string, parse func(string) (int64, error)) ([]int64, error) {
	var points []int64
	var previous int64
	for part := range strings.SplitSeq(text, "|") {
		number, relative := strings.CutPrefix(part, "+")
		point, err := parse(number)
		if err != nil {
			return nil, fmt.Errorf("the point %q is not correct: %w", part, err)
		}
		// As in FFmpeg, the reference is the number in the text. For 1|+2|+3, the points are 1, 3 and 5.
		if relative {
			points = append(points, previous+point)
		} else {
			points = append(points, point)
		}
		previous = point
	}
	return append(points, math.MaxInt64), nil
}

// segment sends each part of a stream to a different output.
type segment struct {
	context   *avfilter.Context
	usesTimes bool    // The points are times. If false, they are numbers of frames or samples.
	points    []int64 // The ends of the parts.
	current   int     // The current part.
	lastPTS   int64   // The time of the last frame.
}

// AcceptsAllSizes tells the link that the size of the frames can change.
func (s *segment) AcceptsAllSizes() {}

// ConfigureInput implements [avfilter.InputConfigurer].
func (s *segment) ConfigureInput(in *avfilter.Link) error {
	if s.usesTimes {
		for i := range s.points[:len(s.points)-1] {
			s.points[i] = avutil.RescaleTime(s.points[i], avutil.Microseconds, in.TimeBase)
		}
	}
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer]. The graph copies all properties from the input.
func (s *segment) ConfigureOutput(*avfilter.Link) error { return nil }

// Activate implements [avfilter.Activator].
func (s *segment) Activate() error {
	in := s.context.Inputs[0]
	if in.Type == avutil.MediaAudio {
		s.limitSamples(in)
	}
	err := s.context.Route(func(frame *avutil.Frame) (output int, err error) {
		s.lastPTS = frame.PTS
		position := frame.PTS
		if !s.usesTimes {
			position = in.FramesOut - 1
			if in.Type == avutil.MediaAudio {
				position = in.SamplesOut - int64(frame.Samples)
			}
		}
		for position >= s.points[s.current] {
			s.finishPart()
		}
		return s.current, nil
	})
	if err == nil && !in.Closed() {
		// The frame can go to an output that needs no frame, while a different output waits. Thus request the next frame now.
		err = s.context.ForwardRequest()
	}
	return err
}

// limitSamples sets the maximum size of the next audio frame, thus the frame ends at the end of a part or before it.
//
// Parameters:
//   - in: the input.
func (s *segment) limitSamples(in *avfilter.Link) {
	for s.points[s.current] <= in.SamplesOut {
		s.finishPart()
	}
	count := s.points[s.current] - in.SamplesOut
	if s.usesTimes {
		count = avutil.RescaleTime(count, avutil.Rational{Num: 1, Den: in.SampleRate}, in.TimeBase)
	} else {
		count = min(count, math.MaxInt32)
	}
	in.MinSamples, in.MaxSamples = 1, int(count)
	if count <= 0 || count > math.MaxInt32 {
		in.MinSamples = 0 // There is no limit.
	}
}

// finishPart ends the output of the current part.
func (s *segment) finishPart() {
	s.context.Outputs[s.current].Finish(io.EOF, s.lastPTS)
	s.current++
}
