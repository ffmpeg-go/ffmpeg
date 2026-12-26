// Filter that mixes audio streams
// Copyright (c) 2012 Justin Ruggles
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

// Ported to Go from libavfilter/af_amix.c in FFmpeg 9.1.

package sound

import (
	"io"
	"math"

	"github.com/ffmpeg-go/ffmpeg/avfilter"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/avutil/eval"
	"github.com/ffmpeg-go/ffmpeg/internal/kernel"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "amix", Description: "Audio mixing.",
		Options: []string{"inputs", "duration", "dropout_transition", "weights", "normalize"},
		Outputs: avfilter.AudioPads, New: newMix,
	})
}

// These are the functions that add the samples of an input to the output. The assembly code of FFmpeg rounds only one
// time for each sample, but its C code rounds two times. The versions here have the same difference.
var (
	accumulateFloat32 = kernel.New(accumulate[float32])
	accumulateFloat64 = kernel.New(accumulate[float64])
)

// accumulate multiplies samples with a factor and adds them to other samples.
//
// Parameters:
//   - dst: the sum. It has the same length as src.
//   - src: the samples.
//   - factor: the factor.
func accumulate[T float32 | float64](dst, src []T, factor T) {
	dst = dst[:len(src)]
	for i, v := range src {
		dst[i] += T(v * factor)
	}
}

// mixDuration selects the end of the output.
type mixDuration int

const (
	mixLongest mixDuration = iota
	mixShortest
	mixFirst
)

// mixInput is the state of an input.
type mixInput struct {
	queue  [][]byte // The samples that are not in the output yet, for each plane.
	count  int      // The number of samples in the queue.
	ended  bool     // No more frames come.
	active bool     // The input is not at its end, or its queue is not empty.
	weight float32  // The weight from the user.
	// norm is the sum of the weights divided by the weight of this input. It decreases slowly after a different input
	// ended. Thus the volume does not change suddenly.
	norm  float32
	scale float32 // The factor for the samples.
}

// span is the size and the time of a frame.
type span struct {
	samples int
	pts     int64
}

// mix adds the samples of all inputs.
type mix struct {
	context    *avfilter.Context
	duration   mixDuration
	transition float32 // The time in seconds of a change of the volume.
	normalize  bool
	weights    float32 // The sum of all weights.
	inputs     []mixInput
	frames     []span // The frames in the queue of the first input. They give the sizes and times of the output frames.
	next       int64  // The time of the next frame.
}

// newMix makes the filter.
func newMix(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	count := o.Int("inputs", 2, 1, math.MaxInt16)
	c.SetInputs(avfilter.NumberedPads("input", avutil.MediaAudio, count))
	m := &mix{
		context: c, inputs: make([]mixInput, count), next: avutil.NoTimestamp,
		duration: avutil.Choice(o, "duration", mixLongest, map[string]mixDuration{
			"longest": mixLongest, "shortest": mixShortest, "first": mixFirst}),
		transition: float32(o.Float("dropout_transition", 2, 0, math.MaxInt32)),
		normalize:  o.Bool("normalize", true),
	}
	m.parseWeights(o.String("weights", "1 1"))
	return m, nil
}

// parseWeights reads the weights of the inputs. The last weight is also for the inputs that have no weight.
//
// Parameters:
//   - text: the weights with one character between them.
func (m *mix) parseWeights(text string) {
	weight, more := 0.0, true
	for i := range m.inputs {
		if more {
			weight, text = eval.ParseNumber(text)
			if more = text != ""; more {
				text = text[1:]
			}
		}
		m.inputs[i].weight = float32(weight)
		m.weights += magnitude(float32(weight))
	}
}

// magnitude returns the absolute value of a number.
func magnitude(v float32) float32 { return max(v, -v) }

// Negotiate implements [avfilter.Negotiator].
func (m *mix) Negotiate() error {
	m.context.SetCommon(avfilter.Formats{SampleFormats: avfilter.NewList(
		avutil.SampleFloat, avutil.SampleFloatPlanar, avutil.SampleDouble, avutil.SampleDoublePlanar)})
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (m *mix) ConfigureOutput(out *avfilter.Link) error {
	out.TimeBase = avutil.Rational{Num: 1, Den: out.SampleRate}
	planes, _ := out.SampleFormat.Planes(out.Layout.Channels)
	for i := range m.inputs {
		in := &m.inputs[i]
		in.active, in.queue, in.norm = true, make([][]byte, planes), m.weights/magnitude(in.weight)
	}
	return nil
}

// updateScales calculates the factor for each input.
//
// Parameters:
//   - samples: the number of samples in the next frame.
func (m *mix) updateScales(samples int) {
	active := float32(0)
	for i := range m.inputs {
		if in := &m.inputs[i]; in.active {
			active += magnitude(in.weight)
		}
	}
	rate := float32(m.context.Outputs[0].SampleRate)
	for i := range m.inputs {
		in := &m.inputs[i]
		weight := magnitude(in.weight)
		if in.norm > active/weight {
			step := m.weights / weight / float32(len(m.inputs))
			in.norm -= float32(step*float32(samples)) / float32(m.transition*rate)
			in.norm = max(in.norm, active/weight)
		}
		switch {
		case !m.normalize:
			in.scale = weight
		case in.weight > 0:
			in.scale = 1 / in.norm
		default:
			in.scale = -1 / in.norm
		}
	}
}

// available returns the number of samples for the next frame. If ready is false, an input must get more samples first. If
// ended is true, all inputs are at their end.
func (m *mix) available() (samples int, ready, ended bool) {
	first := &m.inputs[0]
	samples = math.MaxInt
	if first.active {
		samples = 0
		if len(m.frames) > 0 {
			samples = m.frames[0].samples
		}
	}
	for i := range m.inputs[1:] {
		in := &m.inputs[i+1]
		if !in.active || in.count >= samples {
			continue
		}
		if first.active && !in.ended {
			return 0, false, false
		}
		samples = in.count
	}
	return samples, true, samples == math.MaxInt
}

// makeFrame sends one frame to the output if the inputs have sufficient samples.
func (m *mix) makeFrame() error {
	out := m.context.Outputs[0]
	samples, ready, ended := m.available()
	if ended {
		out.Finish(io.EOF, m.next)
	}
	if !ready || ended {
		return nil
	}
	if m.inputs[0].active {
		m.next = avutil.NoTimestamp
		if len(m.frames) > 0 {
			m.next = m.frames[0].pts
		}
	}
	m.removeFrames(samples)
	m.updateScales(samples)
	if samples == 0 {
		return nil
	}

	frame := out.NewAudioFrame(samples)
	for _, plane := range frame.Data {
		clear(plane)
	}
	_, step := out.SampleFormat.Planes(out.Layout.Channels)
	size := samples * step * out.SampleFormat.Size()
	for i := range m.inputs {
		in := &m.inputs[i]
		if !in.active {
			continue
		}
		for p, plane := range frame.Data {
			if out.SampleFormat.Packed() == avutil.SampleFloat {
				accumulateFloat32.Best(avutil.View[float32](plane[:size]), avutil.View[float32](in.queue[p][:size]), in.scale)
			} else {
				accumulateFloat64.Best(avutil.View[float64](plane[:size]), avutil.View[float64](in.queue[p][:size]), float64(in.scale))
			}
			// The rest is usually empty or short. The start of the queue stays aligned.
			in.queue[p] = in.queue[p][:copy(in.queue[p], in.queue[p][size:])]
		}
		in.count -= samples
	}
	frame.PTS = m.next
	if m.next != avutil.NoTimestamp {
		m.next += int64(samples)
	}
	return out.Push(frame)
}

// removeFrames removes samples from the list of the frames of the first input.
//
// Parameters:
//   - samples: the number of samples.
func (m *mix) removeFrames(samples int) {
	for samples > 0 && len(m.frames) > 0 {
		first := &m.frames[0]
		if first.samples > samples {
			first.samples -= samples
			first.pts += int64(samples)
			return
		}
		samples -= first.samples
		m.frames = m.frames[1:]
	}
}

// add puts a frame in the queue of an input.
//
// Parameters:
//   - index: the index of the input.
//   - frame: the frame. The function releases it.
func (m *mix) add(index int, frame *avutil.Frame) {
	in, format := &m.inputs[index], frame.SampleFormat
	_, step := format.Planes(frame.Layout.Channels)
	for p := range in.queue {
		in.queue[p] = append(in.queue[p], frame.Data[p][:frame.Samples*step*format.Size()]...)
	}
	in.count += frame.Samples
	if index == 0 {
		pts := avutil.RescaleTime(frame.PTS, m.context.Inputs[0].TimeBase, m.context.Outputs[0].TimeBase)
		m.frames = append(m.frames, span{frame.Samples, pts})
	}
	frame.Release()
}

// Activate implements [avfilter.Activator].
func (m *mix) Activate() error {
	c := m.context
	if c.StopIfClosed() {
		return nil
	}
	out := c.Outputs[0]
	for i, link := range c.Inputs {
		if frame := link.Next(); frame != nil {
			m.add(i, frame)
			if err := m.makeFrame(); err != nil {
				return err
			}
		}
	}
	active := 0
	for i, link := range c.Inputs {
		in := &m.inputs[i]
		if status, pts := link.Status(); status == io.EOF {
			in.ended = true
			if in.count == 0 {
				if in.active = false; len(m.inputs) == 1 {
					out.Finish(status, pts)
					return nil
				}
			}
		}
		if in.active {
			active++
		}
	}
	if active == 0 || m.duration == mixFirst && !m.inputs[0].active || m.duration == mixShortest && active < len(m.inputs) {
		out.Finish(io.EOF, m.next)
		return nil
	}
	if out.Wanted() {
		return m.request()
	}
	return nil
}

// request asks one input for a frame. If all inputs have sufficient samples, it makes a frame.
func (m *mix) request() error {
	needed := 1
	if m.inputs[0].active {
		if len(m.frames) == 0 {
			m.context.Inputs[0].Request()
			return nil
		}
		needed = m.frames[0].samples
	}
	if needed == 1 && m.duration == mixFirst {
		needed = m.inputs[0].count
	}
	for i := range m.inputs[1:] {
		if in := &m.inputs[i+1]; !in.ended && in.count < needed {
			m.context.Inputs[i+1].Request()
			return nil
		}
	}
	return m.makeFrame()
}
