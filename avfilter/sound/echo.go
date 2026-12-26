// Echo
// Copyright (c) 2013 Paul B Mahol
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

// Ported to Go from libavfilter/af_aecho.c in FFmpeg 9.1.

package sound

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
	avfilter.Register(&avfilter.Descriptor{
		Name: "aecho", Description: "Add echoing to the audio.", Options: []string{"in_gain", "out_gain", "delays", "decays"},
		Inputs: avfilter.AudioPads, Outputs: avfilter.AudioPads, New: newEcho,
	})
}

// echo adds quieter copies of the sound after some time.
type echo struct {
	tail
	inGain, outGain float64
	delays, decays  []float32 // The time in milliseconds and the volume of each copy.
	samples         []int     // The delays in samples.
	lines           []echoLine
}

// newEcho makes the filter.
func newEcho(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	e := &echo{
		tail:    tail{context: c, next: avutil.NoTimestamp},
		inGain:  float64(float32(o.Float("in_gain", 0.6, 0, 1))),
		outGain: float64(float32(o.Float("out_gain", 0.3, 0, 1))),
	}
	var err error
	if e.delays, err = parseList(o.String("delays", "1000"), 90000); err != nil {
		return nil, err
	}
	if e.decays, err = parseList(o.String("decays", "0.5"), 1); err != nil {
		return nil, err
	}
	if len(e.delays) != len(e.decays) {
		return nil, fmt.Errorf("there are %d delays and %d decays", len(e.delays), len(e.decays))
	}
	return e, nil
}

// parseList reads numbers with "|" between them. The numbers are more than 0.
//
// Parameters:
//   - text: the numbers.
//   - limit: the largest permitted number.
func parseList(text string, limit float32) ([]float32, error) {
	var values []float32
	for part := range strings.SplitSeq(text, "|") {
		v, err := strconv.ParseFloat(strings.TrimSpace(part), 32)
		if err != nil || !(v > 0 && float32(v) <= limit) {
			return nil, fmt.Errorf("%q is not a number from 0 to %v", part, limit)
		}
		values = append(values, float32(v))
	}
	return values, nil
}

// Negotiate implements [avfilter.Negotiator].
func (e *echo) Negotiate() error {
	e.context.SetCommon(avfilter.Formats{SampleFormats: avfilter.NewList(avutil.SampleS16Planar, avutil.SampleS32Planar,
		avutil.SampleFloatPlanar, avutil.SampleDoublePlanar)})
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (e *echo) ConfigureOutput(out *avfilter.Link) error {
	e.samples = make([]int, len(e.delays))
	longest := 0
	for i, delay := range e.delays {
		e.samples[i] = int(float64(float32(delay*float32(out.SampleRate))) / 1000)
		longest = max(longest, e.samples[i])
	}
	if longest == 0 {
		return errors.New("the delays are too short")
	}
	for i, n := range e.samples {
		if n == 0 {
			e.samples[i] = longest // FFmpeg also has this result, because it reads the oldest sample.
		}
	}
	e.length = int64(longest)
	e.lines = make([]echoLine, out.Layout.Channels)
	for i := range e.lines {
		switch out.SampleFormat {
		case avutil.SampleS16Planar:
			e.lines[i] = newEchoMemory(e, longest, math.MinInt16, math.MaxInt16, addScaled32[int16])
		case avutil.SampleS32Planar:
			e.lines[i] = newEchoMemory(e, longest, math.MinInt32, math.MaxInt32, addScaled32[int32])
		case avutil.SampleFloatPlanar:
			e.lines[i] = newEchoMemory(e, longest, -1, 1, addScaled32[float32])
		case avutil.SampleDoublePlanar:
			e.lines[i] = newEchoMemory(e, longest, -1, 1, addScaled64)
		}
	}
	return nil
}

// Activate implements [avfilter.Activator].
func (e *echo) Activate() error {
	if e.context.StopIfClosed() {
		return nil
	}
	return e.activate(func(frame *avutil.Frame) error {
		if err := frame.MakeWritable(); err != nil {
			frame.Release()
			return err
		}
		for i, plane := range frame.Data {
			e.lines[i].process(plane)
		}
		e.next = frame.PTS
		e.advance(frame.Samples)
		return e.context.Outputs[0].Push(frame)
	})
}

// echoLine keeps the last samples of a channel and adds the copies.
type echoLine interface{ process(samples []byte) }

// echoChunk is the largest number of samples that a line processes at a time.
const echoChunk = 512

// echoMemory is an [echoLine] for samples of the type T.
type echoMemory[T int16 | int32 | float32 | float64] struct {
	*echo
	low, high float64
	add       func(sum []float64, samples []T, factor float32)
	past      []T // A ring with the last input samples. A chunk can be added to it before the oldest samples are used.
	position  int // The position of the next sample in the ring.
}

// newEchoMemory makes a line.
//
// Parameters:
//   - e: the filter.
//   - longest: the longest delay in samples.
//   - low, high: the limits of the output.
//   - add: adds scaled samples to a sum.
func newEchoMemory[T int16 | int32 | float32 | float64](e *echo, longest int, low, high float64,
	add func(sum []float64, samples []T, factor float32)) echoLine {
	return &echoMemory[T]{echo: e, low: low, high: high, add: add, past: make([]T, longest+echoChunk)}
}

// addScaled32 adds samples to a sum. It calculates each product with 32 bits.
//
// Parameters:
//   - sum: the sum.
//   - samples: the samples.
//   - factor: the factor for the samples.
func addScaled32[T int16 | int32 | float32](sum []float64, samples []T, factor float32) {
	sum = sum[:len(samples)]
	for i, x := range samples {
		sum[i] += float64(float32(float32(x) * factor))
	}
}

// addScaled64 is the same as [addScaled32], but it calculates each product with 64 bits.
func addScaled64(sum, samples []float64, factor float32) {
	sum = sum[:len(samples)]
	for i, x := range samples {
		sum[i] += float64(x * float64(factor))
	}
}

// process implements [echoLine].
func (m *echoMemory[T]) process(plane []byte) {
	var sums [echoChunk]float64
	for samples := avutil.View[T](plane); len(samples) > 0; {
		n := min(len(samples), echoChunk, len(m.past)-m.position)
		chunk, sum := samples[:n], sums[:n]
		copy(m.past[m.position:], chunk)
		for i, x := range chunk {
			sum[i] = float64(float64(x) * m.inGain)
		}
		for i, factor := range m.decays {
			start := m.position - m.samples[i]
			first := 0
			if start < 0 { // The old samples start near the end of the ring.
				first = min(n, -start)
				m.add(sum[:first], m.past[start+len(m.past):][:first], factor)
			}
			if first < n {
				m.add(sum[first:], m.past[start+first:][:n-first], factor)
			}
		}
		for i, y := range sum {
			chunk[i] = T(max(m.low, min(m.high, float64(y*m.outGain))))
		}
		samples = samples[n:]
		if m.position += n; m.position == len(m.past) {
			m.position = 0
		}
	}
}
