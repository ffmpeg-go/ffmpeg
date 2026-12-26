// filter that adds copies of the sound with a delay that changes
// Copyright (c) 1998 Juergen Mueller And Sundry Contributors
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

// Ported to Go from libavfilter/af_chorus.c in FFmpeg 9.1.

//
// This source code is freely redistributable and may be used for
// any purpose.  This copyright notice must be maintained.
// Juergen Mueller And Sundry Contributors are not responsible for
// the consequences of using this software.

package sound

import (
	"errors"
	"fmt"
	"math"
	"strconv"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	registerEffects(effectKind{
		name: "chorus", description: "Add a chorus effect to the audio.",
		options: []string{"in_gain", "out_gain", "delays", "decays", "speeds", "depths"},
		formats: []avutil.SampleFormat{avutil.SampleFloatPlanar}, make: newChorus, wrap: withTail,
	})
}

// chorus adds copies of the sound. The delay of each copy changes periodically.
type chorus struct {
	inGain, outGain float32
	voices          []voice
	rings           [][]float32 // The last samples of each channel.
	oldest          int         // The position in the rings.
}

// voice is a copy of the sound.
type voice struct {
	delay, depth float32 // The delay, and the quantity that the wave adds to it, in milliseconds.
	decay        float32 // The volume.
	speed        float32 // The frequency of the wave.
	delays       []int   // The delays for one period, in samples.
	next         int
}

// newChorus makes the filter chorus.
//
// Parameters:
//   - o: the options.
func newChorus(o *avutil.Options) (processor, error) {
	c := &chorus{inGain: float32(o.Float("in_gain", 0.4, 0, 1)), outGain: float32(o.Float("out_gain", 0.4, 0, 1))}
	for _, list := range []struct {
		name  string
		value func(v *voice) *float32
	}{
		{"delays", func(v *voice) *float32 { return &v.delay }},
		{"decays", func(v *voice) *float32 { return &v.decay }},
		{"speeds", func(v *voice) *float32 { return &v.speed }},
		{"depths", func(v *voice) *float32 { return &v.depth }},
	} {
		values, err := parseFields(o.String(list.name, ""), func(text string) (float32, error) {
			v, err := strconv.ParseFloat(text, 32)
			return float32(v), err
		})
		if err != nil {
			return nil, fmt.Errorf("the option %s: %w", list.name, err)
		}
		if c.voices == nil {
			c.voices = make([]voice, len(values))
		}
		if len(values) != len(c.voices) {
			return nil, errors.New("the numbers of delays, decays, speeds and depths are different")
		}
		for i, v := range values {
			*list.value(&c.voices[i]) = v
		}
	}
	for _, v := range c.voices {
		if !(v.speed > 0 && v.delay >= 0 && v.depth >= 0) {
			return nil, errors.New("a speed must be more than 0, and a delay or a depth must not be negative")
		}
	}
	return c, nil
}

// configure implements [processor].
func (c *chorus) configure(in *avfilter.Link) error {
	rate, size := float32(in.SampleRate), 0
	for i := range c.voices {
		v := &c.voices[i]
		length := int(min(float64(rate/v.speed), math.MaxInt32))
		if length < 1 {
			return fmt.Errorf("the speed %v is larger than the sample rate %d", v.speed, in.SampleRate)
		}
		depth := int(float64(float32(v.depth*rate)) / 1000)
		v.delays = roundTable(waveTable(waveSine, length, 0, float64(depth), 0))
		size = max(size, int(float64(float32((v.delay+v.depth)*rate))/1000))
	}
	if size == 0 {
		return errors.New("the delays are too short")
	}
	c.rings = make([][]float32, in.Layout.Channels)
	for i := range c.rings {
		c.rings[i] = make([]float32, size)
	}
	return nil
}

// remaining returns the number of samples after the end of the input.
func (c *chorus) remaining() int64 { return int64(len(c.rings[0])) }

// process implements [processor].
func (c *chorus) process(frame *avutil.Frame, _ bool) {
	size := len(c.rings[0])
	eachChannel(frame, func(channel int, samples []float32, _ int) {
		ring := c.rings[channel]
		oldest := c.oldest
		for i, sample := range samples {
			sum := float32(sample * c.inGain)
			for j := range c.voices {
				v := &c.voices[j]
				delay := v.delays[(v.next+i)%len(v.delays)]
				sum += float32(ring[wrap(size+oldest-delay, size)] * v.decay)
			}
			samples[i] = sum * c.outGain
			ring[oldest] = sample
			oldest = wrap(oldest+1, size)
		}
	})
	c.oldest = (c.oldest + frame.Samples) % size
	for i := range c.voices {
		v := &c.voices[i]
		v.next = (v.next + frame.Samples) % len(v.delays)
	}
}
