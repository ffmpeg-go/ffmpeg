// selection of streams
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

// Ported to Go from libavfilter/f_streamselect.c in FFmpeg 9.1.

package flow

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	for _, v := range []variant{
		{"streamselect", "Select video streams", avfilter.VideoPads},
		{"astreamselect", "Select audio streams", avfilter.AudioPads},
	} {
		avfilter.Register(&avfilter.Descriptor{
			Name: v.name, Description: v.description, Options: []string{"inputs", "map"},
			Commands: avfilter.Only("map"),
			New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
				s := &streamSelector{context: c}
				count := o.Int("inputs", 2, 2, math.MaxInt32)
				for _, text := range strings.Fields(o.String("map", "")) {
					index, err := strconv.ParseInt(text, 0, 32)
					if err != nil || index < 0 || int(index) >= count {
						return nil, fmt.Errorf("there is no input %q, because the filter has %d inputs", text, count)
					}
					s.sources = append(s.sources, int(index))
				}
				if len(s.sources) == 0 {
					return nil, errors.New("the option map is necessary")
				}
				if len(s.sources) > count {
					return nil, fmt.Errorf("the option map has more than %d numbers", count)
				}
				c.SetInputs(avfilter.NumberedPads("input", v.pads[0].Type, count))
				c.SetOutputs(avfilter.NumberedPads("output", v.pads[0].Type, len(s.sources)))
				return s, nil
			},
		})
	}
}

// streamSelector sends the frames of one input to each output. It synchronizes all inputs.
type streamSelector struct {
	avfilter.Synchronizer
	context *avfilter.Context
	sources []int   // The index of the input for each output.
	lastPTS []int64 // The time of the last frame that the filter sent, for each input.
}

// AcceptsAllSizes tells the link that the size of the frames can change.
func (s *streamSelector) AcceptsAllSizes() {}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (s *streamSelector) ConfigureOutput(out *avfilter.Link) error {
	c := s.context
	for i, source := range s.sources {
		if c.Outputs[i] == out {
			out.Properties = c.Inputs[source].Properties
		}
	}
	if s.Inputs != nil {
		return nil
	}
	s.lastPTS = make([]int64, len(c.Inputs))
	inputs := make([]avfilter.SyncInput, len(c.Inputs))
	for i := range inputs {
		inputs[i] = avfilter.SyncInput{Level: 1, Before: avfilter.ExtensionStop, After: avfilter.ExtensionStop}
	}
	return s.Start(c, avfilter.SyncOptions{RepeatLast: true}, s.send, inputs...)
}

// Succeed implements [avfilter.Successor].
func (s *streamSelector) Succeed(previous avfilter.Filter) {
	s.Synchronizer.Succeed(previous)
	s.lastPTS = previous.(*streamSelector).lastPTS
}

// send gives the current frames to the outputs.
func (s *streamSelector) send() error {
	c := s.context
	sent := false
	for i, source := range s.sources {
		out, frame := c.Outputs[i], s.Current(source)
		// The event can come from a different input. A video then repeats the frame.
		repeated := out.Type == avutil.MediaAudio && s.lastPTS[source] == frame.PTS && out.FramesIn > 0
		if repeated || out.Closed() {
			continue
		}
		s.lastPTS[source] = frame.PTS
		frame = frame.Share()
		frame.PTS = avutil.RescaleTime(s.PTS, s.TimeBase, out.TimeBase)
		if err := out.Push(frame); err != nil {
			return err
		}
		sent = true
	}
	if !sent {
		c.SetReady()
	}
	return nil
}
