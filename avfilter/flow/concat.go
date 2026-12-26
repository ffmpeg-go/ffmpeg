// Audio and video concatenation
// Copyright (c) 2012 Nicolas George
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

// Ported to Go from libavfilter/avf_concat.c in FFmpeg 9.1.

package flow

import (
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "concat", Description: "Concatenate audio and video streams.",
		Options: []string{"n", "v", "a", "unsafe"}, New: newConcat,
	})
}

// concat sends the segments one after the other. Each segment has one input for each output.
type concat struct {
	context *avfilter.Context
	unsafe  bool // Accept video inputs with different sizes.
	first   int  // The number of the first input of the present segment.
	offset  int64
	active  int // The number of inputs of the present segment that are not at their end.
	inputs  []concatInput
	silence []concatSilence // The silence that each output needs before the next segment.
}

// concatInput describes the progress of an input.
type concatInput struct {
	end    int64 // The time of the end of the last frame.
	frames int64
	ended  bool
}

// concatSilence is the silence between a short audio stream and the next segment.
type concatSilence struct{ end, samples int64 }

// newConcat makes the filter.
func newConcat(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	segments := o.Int("n", 2, 1, math.MaxInt32)
	video, audio := o.Int("v", 1, 0, math.MaxInt32), o.Int("a", 0, 0, math.MaxInt32)
	f := &concat{context: c, unsafe: o.Bool("unsafe", false)}
	streams := video + audio
	if streams == 0 || streams > 1<<15 || segments > 1<<15/streams {
		return nil, errors.New("the number of streams is not possible")
	}
	// pads returns the pads for one segment or for the outputs.
	pads := func(prefix string) (pads []avfilter.Pad) {
		for i := range video {
			pads = append(pads, avfilter.Pad{Name: fmt.Sprintf("%s:v%d", prefix, i), Type: avutil.MediaVideo})
		}
		for i := range audio {
			pads = append(pads, avfilter.Pad{Name: fmt.Sprintf("%s:a%d", prefix, i), Type: avutil.MediaAudio})
		}
		return pads
	}
	var inputs []avfilter.Pad
	for segment := range segments {
		inputs = append(inputs, pads(fmt.Sprintf("in%d", segment))...)
	}
	c.SetInputs(inputs)
	c.SetOutputs(pads("out"))
	f.active, f.inputs, f.silence = streams, make([]concatInput, len(inputs)), make([]concatSilence, streams)
	return f, nil
}

// Negotiate implements [avfilter.Negotiator]. The inputs for one output must have the same format.
func (f *concat) Negotiate() error {
	c := f.context
	for i, out := range c.Outputs {
		formats := avfilter.Formats{PixelFormats: avfilter.AnyPixelFormat(nil)}
		if out.Type == avutil.MediaAudio {
			formats = avfilter.AnyAudio()
		}
		out.From = formats
		for j := i; j < len(c.Inputs); j += len(c.Outputs) {
			c.Inputs[j].To = formats
		}
	}
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (f *concat) ConfigureOutput(out *avfilter.Link) error {
	c := f.context
	index := 0
	for c.Outputs[index] != out {
		index++
	}
	in := c.Inputs[index]
	out.TimeBase = avutil.Microseconds
	if out.Type == avutil.MediaAudio {
		return nil
	}
	out.Width, out.Height, out.SampleAspect, out.FrameRate = in.Width, in.Height, in.SampleAspect, in.FrameRate
	for i := index + len(c.Outputs); i < len(c.Inputs); i += len(c.Outputs) {
		in := c.Inputs[i]
		if in.FrameRate != out.FrameRate {
			out.FrameRate = avutil.Rational{Num: 1} // The frame rate of the output is not constant.
		}
		if out.SampleAspect.Num == 0 {
			out.SampleAspect = in.SampleAspect
		}
		sameAspect := in.SampleAspect.Den == out.SampleAspect.Den && (in.SampleAspect.Num == 0 || in.SampleAspect.Num == out.SampleAspect.Num)
		if !f.unsafe && (in.Width != out.Width || in.Height != out.Height || !sameAspect) {
			return fmt.Errorf("input %d (size %dx%d, SAR %s) does not match the output (size %dx%d, SAR %s)",
				i, in.Width, in.Height, in.SampleAspect, out.Width, out.Height, out.SampleAspect)
		}
	}
	return nil
}

// Activate implements [avfilter.Activator].
func (f *concat) Activate() error {
	c := f.context
	for i, out := range c.Outputs {
		if !out.Closed() {
			continue
		}
		for j := i; j < len(c.Inputs); j += len(c.Outputs) {
			if !f.inputs[j].ended {
				f.inputs[j].ended = true
				c.Inputs[j].Close()
				return nil
			}
		}
	}
	if f.first < len(c.Inputs) {
		for i := range c.Outputs {
			if f.needsSilence(i) {
				continue
			}
			if frame := c.Inputs[f.first+i].Next(); frame != nil {
				c.SetReady()
				return f.push(i, frame)
			}
		}
		for i := range c.Outputs {
			if f.needsSilence(i) || f.inputs[f.first+i].ended {
				continue
			}
			if status, pts := c.Inputs[f.first+i].Status(); status != nil {
				c.SetReady()
				return f.finishInput(i, status, pts)
			}
		}
	}
	return f.request()
}

// needsSilence tells if an output must get silence before the frames of the present segment.
//
// Parameters:
//   - output: the number of the output.
func (f *concat) needsSilence(output int) bool {
	return f.silence[output].samples > 0 && !f.context.Outputs[output].Closed()
}

// push sends a frame to an output.
//
// Parameters:
//   - output: the number of the output.
//   - frame: the frame. It belongs to the function.
func (f *concat) push(output int, frame *avutil.Frame) error {
	in, out, state := f.context.Inputs[f.first+output], f.context.Outputs[output], &f.inputs[f.first+output]
	frame.PTS = avutil.RescaleTime(frame.PTS, in.TimeBase, out.TimeBase)
	frame.Duration = avutil.RescaleTime(frame.Duration, in.TimeBase, out.TimeBase)
	state.end = frame.PTS
	state.frames++
	if in.Type == avutil.MediaAudio {
		state.end += avutil.RescaleTime(int64(frame.Samples), avutil.Rational{Num: 1, Den: in.SampleRate}, out.TimeBase)
	} else if state.frames >= 2 {
		// The end is after one mean duration of the frames.
		state.end = avutil.Rescale(state.end, state.frames, state.frames-1, avutil.RoundNearest)
	}
	frame.PTS += f.offset
	return out.Push(frame)
}

// finishInput notes the end of an input. When all inputs of a segment are at the end, the next segment starts.
//
// Parameters:
//   - output: the number of the output that the input is for.
//   - status, pts: the end of the input.
func (f *concat) finishInput(output int, status error, pts int64) error {
	c := f.context
	f.inputs[f.first+output].ended = true
	f.active--
	if f.first+len(c.Outputs) >= len(c.Inputs) {
		out := c.Outputs[output]
		out.Finish(status, f.offset+avutil.RescaleTime(pts, c.Inputs[f.first+output].TimeBase, out.TimeBase))
	}
	if f.active > 0 {
		return nil
	}

	segment := f.inputs[f.first:][:len(c.Outputs)]
	length := segment[0].end
	for _, in := range segment {
		length = max(length, in.end)
	}
	f.offset += length
	f.first += len(c.Outputs)
	f.active = len(c.Outputs)
	if f.first == len(c.Inputs) {
		return nil
	}
	for i, out := range c.Outputs {
		if out.Type == avutil.MediaAudio {
			samples := avutil.RescaleTime(length-segment[i].end, out.TimeBase, avutil.Rational{Num: 1, Den: out.SampleRate})
			f.silence[i] = concatSilence{f.offset, f.silence[i].samples + samples}
		}
	}
	return nil
}

// request makes silence, or asks the inputs for frames, if an output needs a frame.
func (f *concat) request() error {
	c := f.context
	err := avfilter.ErrNotReady
	for i, out := range c.Outputs {
		switch {
		case !out.Wanted():
			continue
		case f.needsSilence(i):
			return f.pushSilence(i)
		case f.first >= len(c.Inputs):
			return io.EOF
		case !f.inputs[f.first+i].ended:
			c.Inputs[f.first+i].Request()
			err = nil
			continue
		}
		// This stream is complete, but the segment is not.
		for j := range c.Outputs {
			if f.needsSilence(j) {
				return f.pushSilence(j)
			}
			if !f.inputs[f.first+j].ended {
				c.Inputs[f.first+j].Request()
			}
		}
		return nil
	}
	return err
}

// pushSilence sends one frame of silence.
//
// Parameters:
//   - output: the number of the output.
func (f *concat) pushSilence(output int) error {
	out, silence := f.context.Outputs[output], &f.silence[output]
	unit := avutil.Rational{Num: 1, Den: out.SampleRate}
	count := min(int64(max(9600, out.SampleRate/5)), silence.samples)
	frame := out.NewAudioFrame(int(count))
	for _, plane := range frame.Data {
		frame.SampleFormat.Silence(plane)
	}
	frame.PTS = silence.end - avutil.RescaleTime(silence.samples, unit, out.TimeBase)
	silence.samples -= count
	return out.Push(frame)
}
