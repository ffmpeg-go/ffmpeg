// libSoX effect: stereo reverberation
// Copyright (c) 2007 robs@users.sourceforge.net
// Filter design based on freeverb by Jezar at Dreampoint.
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

// Ported to Go from src/reverb.c in sox_ng 14.9.0.1.

package echo

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/sox/effect"
)

func init() {
	effect.Register(&effect.Descriptor{Name: "reverb",
		Usage: "[-w] [reverberance(50) [HF-damping(50) [room-scale(100) [stereo-depth(100) [pre-delay(0) [wet-gain(0)]]]]]]",
		New:   newReverb})
}

// These are the lengths of the filters at 44100 Hz, and the difference between the two output channels.
var (
	combLengths    = [...]float64{1116, 1188, 1277, 1356, 1422, 1491, 1557, 1617}
	allpassLengths = [...]float64{225, 341, 441, 556}
)

// stereoDifference is the difference between the lengths of the filters for the left and the right output.
const stereoDifference = 12

// reverb is the effect "reverb". It adds the echoes of a room.
type reverb struct {
	wetOnly                               bool // The output does not contain the input.
	reverberance, damping, scale          float64
	stereoDepth, preDelay, wetGain        float64
	context                               *effect.Context
	feedback, highDamping, gain, dryLevel float32
}

// newReverb makes the effect "reverb".
func newReverb(args []string) (effect.Effect, error) {
	a := effect.Arguments{List: args}
	r := &reverb{wetOnly: a.Flag("-w") || a.Flag("--wet-only")}
	r.reverberance = a.Number("reverberance", 50, 0, 100)
	r.damping = a.Number("HF-damping", 50, 0, 100)
	r.scale = a.Number("room-scale", 100, 0, 100)
	r.stereoDepth = a.Number("stereo-depth", 100, 0, 100)
	r.preDelay = a.Number("pre-delay", 0, 0, 500)
	r.wetGain = a.Number("wet-gain", 0, -10, 10)
	return r, a.Finish()
}

// Start implements [effect.Effect].
func (r *reverb) Start(c *effect.Context) ([]effect.Processor, error) {
	r.context = c
	if c.In.Channels > 2 && r.stereoDepth > 0 {
		c.Warn("the argument stereo-depth has no effect with more than 2 channels")
		r.stereoDepth = 0
	}
	// These constants give the limits of the feedback.
	a := -1 / math.Log(1-.3)
	b := 100 / (float64(math.Log(1-.98)*a) + 1)
	r.feedback = float32(1 - libm.Exp((r.reverberance-b)/(a*b)))
	r.highDamping = float32(float64(r.damping/100*.3) + .2)
	r.gain = float32(effect.FromDecibels(r.wetGain) * .015)
	dry := 0.
	if !r.wetOnly {
		dry = 1
	}
	r.dryLevel = float32(dry)
	c.ReduceHeadroom(dry + float64(2*effect.FromDecibels(max(0, r.wetGain))))

	if r.stereoDepth == 0 {
		return effect.PerChannel(c, func(int) effect.Processor { return newReverbMixer(r, 1, 1) }), nil
	}
	c.Out.Channels = 2
	return effect.Together(newReverbMixer(r, c.In.Channels, 2)), nil
}

// reverbMixer makes the output from one or two rooms. Each input channel has a room, and each room has the same number of
// outputs as the effect.
type reverbMixer struct {
	*reverb
	rooms   []*room
	outputs int
}

// newReverbMixer makes the rooms.
//
// Parameters:
//   - r: the arguments of the effect.
//   - inputs, outputs: the numbers of channels.
func newReverbMixer(r *reverb, inputs, outputs int) *reverbMixer {
	m := &reverbMixer{reverb: r, outputs: outputs}
	for range inputs {
		m.rooms = append(m.rooms, newRoom(r, outputs))
	}
	return m
}

// Flow implements [effect.Processor].
func (m *reverbMixer) Flow(in, out []int32) (int, int, error) {
	inputs := len(m.rooms)
	frames := min(len(in)/inputs, len(out)/m.outputs)
	if frames == 0 {
		return 0, 0, nil
	}
	for i, r := range m.rooms {
		r.process(in[i:], inputs, frames, &m.context.Clips)
	}
	for w := range m.outputs {
		first, dry := m.rooms[0].wet[w], m.rooms[min(w, inputs-1)].dry
		if inputs == 2 {
			second := m.rooms[1].wet[w]
			for i := range frames {
				v := float32(m.dryLevel*dry[i]) + float32(.5*(first[i]+second[i]))
				out[i*m.outputs+w] = effect.FromFloat32(v, &m.context.Clips)
			}
		} else {
			for i := range frames {
				out[i*m.outputs+w] = effect.FromFloat32(float32(m.dryLevel*dry[i])+first[i], &m.context.Clips)
			}
		}
	}
	return frames * inputs, frames * m.outputs, nil
}

// room makes the echoes of one input channel.
type room struct {
	*reverb
	filters [][]roomFilter // The filters for each output.
	early   line           // The delay before the echoes start.
	dry     []float32      // The input.
	wet     [][]float32    // The echoes for each output.
}

// roomFilter is a delay line with feedback.
type roomFilter struct {
	samples  []float32
	position int
	store    float32 // The output of the low-pass filter. Only the comb filters use it.
}

// newRoom makes the filters.
//
// Parameters:
//   - r: the arguments of the effect.
//   - outputs: the number of outputs.
func newRoom(r *reverb, outputs int) *room {
	rate := r.context.In.Rate
	m := &room{reverb: r, early: newLine(int(float64(r.preDelay/1000*rate) + .5)), wet: make([][]float32, outputs)}
	ratio, scale := rate*(1/44100.), float64(r.scale/100*.9)+.1
	for w := range outputs {
		offset := float64(w) * (r.stereoDepth / 100)
		var filters []roomFilter
		add := func(scale, length float64) {
			size := int(float64(scale*(length+float64(stereoDifference*offset))) + .5)
			filters = append(filters, roomFilter{samples: make([]float32, max(size, 1))})
			offset = -offset
		}
		for _, length := range combLengths {
			add(scale*ratio, length)
		}
		for _, length := range allpassLengths {
			add(ratio, length)
		}
		m.filters = append(m.filters, filters)
	}
	return m
}

// process calculates the fields dry and wet.
//
// Parameters:
//   - in: the samples.
//   - step: the distance between two samples in the list.
//   - n: the number of samples.
//   - clips: counts the samples that are too large.
func (r *room) process(in []int32, step, n int, clips *int64) {
	r.dry = r.early.extend(n)
	for i := range r.dry {
		r.dry[i] = effect.ToFloat32(in[i*step], clips)
	}
	source := r.early.delayed(n, r.early.length)
	for w, filters := range r.filters {
		if cap(r.wet[w]) < n {
			r.wet[w] = make([]float32, n)
		}
		out := r.wet[w][:n]
		r.wet[w] = out
		clear(out)
		// The order of the filters is the same as in SoX, because it changes the last bits.
		for i := len(combLengths) - 1; i >= 0; i-- {
			filters[i].comb(source, out, r.feedback, r.highDamping)
		}
		for i := len(filters) - 1; i >= len(combLengths); i-- {
			filters[i].allpass(out)
		}
		for i := range out {
			out[i] *= r.gain
		}
	}
}

// comb adds the output of a comb filter with a low-pass filter in its feedback.
//
// Parameters:
//   - in: the input.
//   - out: the sum of the filters.
//   - feedback: the level of the feedback.
//   - damping: the strength of the low-pass filter.
func (f *roomFilter) comb(in, out []float32, feedback, damping float32) {
	store, position := f.store, f.position
	out = out[:len(in)]
	for i, v := range in {
		delayed := f.samples[position]
		store = delayed + float32((store-delayed)*damping)
		f.samples[position] = v + float32(store*feedback)
		if position++; position == len(f.samples) {
			position = 0
		}
		out[i] += delayed
	}
	f.store, f.position = store, position
}

// allpass sends samples through an all-pass filter.
//
// Parameters:
//   - samples: the samples, which the function changes.
func (f *roomFilter) allpass(samples []float32) {
	position := f.position
	for i, v := range samples {
		delayed := f.samples[position]
		f.samples[position] = v + float32(delayed*.5)
		if position++; position == len(f.samples) {
			position = 0
		}
		samples[i] = delayed - v
	}
	f.position = position
}
