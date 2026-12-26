// libSoX effect: change tempo (and duration) or pitch (maintain duration)
// Copyright (c) 2007,8 robs@users.sourceforge.net
// Based on ideas from Olli Parviainen's SoundTouch Library.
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

// Ported to Go from src/tempo.c in sox_ng 14.9.0.1.

package tempo

import (
	"errors"
	"fmt"
	"math"
	"strconv"

	"github.com/avsuite-go/ffmpeg/sox/effect"
	"github.com/avsuite-go/ffmpeg/sox/internal/dsp"
)

func init() {
	effect.Register(
		&effect.Descriptor{Name: "tempo", Usage: "[-q] [-m|-s|-l] factor [segment [search [overlap]]]", New: newTempo},
		&effect.Descriptor{Name: "pitch", Usage: "[-q] shift [segment [search [overlap]]]", New: newPitch},
	)
}

// profile has the usual lengths for a type of sound.
type profile struct {
	segment         float64 // The length of a segment in milliseconds.
	power           float64 // The effect of the factor on this length.
	overlap, search float64 // The length of the segment divided by the length of the overlap and of the search.
}

// profiles has the profile for each option. The letter 0 is for no option.
var profiles = map[byte]profile{
	0:   {82, 0, 6.833, 5.587},
	'm': {82, 1, 7, 6},
	's': {35, .33, 2.5, 2.14},
	'l': {20, 1, 2, math.Inf(1)},
}

// tempo is the effect "tempo". It changes the length of a sound, but not its pitch.
type tempo struct {
	quick                    bool    // Do not examine each position.
	factor                   float64 // The input length divided by the output length.
	segment, search, overlap float64 // The lengths in milliseconds.
	resample                 bool    // Change the sample rate, so that the length does not change, but the pitch does.
}

// newTempo makes the effect "tempo".
func newTempo(args []string) (effect.Effect, error) { return parseTempo(args) }

// parseTempo reads the arguments of the effect "tempo".
//
// Parameters:
//   - args: the arguments.
func parseTempo(args []string) (*tempo, error) {
	a := effect.Arguments{List: args}
	t := &tempo{}
	selected := profiles[0]
	for {
		option, _ := a.Option("qmls")
		if option == 0 {
			break
		}
		if option == 'q' {
			t.quick = true
		} else {
			selected = profiles[option]
		}
	}
	const missing = -1
	t.factor = a.Number("factor", missing, .1, 100)
	usual := max(10, selected.segment/max(math.Pow(t.factor, selected.power), 1))
	t.segment = a.Number("segment", usual, 10, 120)
	t.search = a.Number("search", t.segment/selected.search, 0, 30)
	t.overlap = min(a.Number("overlap", t.segment/selected.overlap, 0, 30), t.segment/2)
	if err := a.Finish(); err != nil {
		return nil, err
	}
	if t.factor == missing {
		return nil, effect.ErrUsage
	}
	return t, nil
}

// newPitch makes the effect "pitch". It changes the length and the sample rate. A subsequent effect "rate" then changes the
// samples.
func newPitch(args []string) (effect.Effect, error) {
	var options []string
	if len(args) > 0 && args[0] == "-q" {
		options, args = args[:1], args[1:]
	}
	if len(args) == 0 {
		return nil, effect.ErrUsage
	}
	cents, err := effect.ParseNumber("shift", args[0])
	if err != nil {
		return nil, err
	}
	factor := 1 / math.Pow(2, cents/1200)
	if factor < .1 || factor > 100 {
		return nil, fmt.Errorf("the shift %q must be from %.0f to %.0f", args[0], -1200*math.Log2(100), 1200*math.Log2(10))
	}
	// SoX gives the factor as a text with six digits to the other effect.
	list := append(append([]string{}, options...), strconv.FormatFloat(factor, 'g', 6, 64))
	t, err := parseTempo(append(list, args[1:]...))
	if err != nil {
		return nil, err
	}
	t.resample = true
	return t, nil
}

// Start implements [effect.Effect].
func (t *tempo) Start(c *effect.Context) ([]effect.Processor, error) {
	if t.factor == 1 {
		return nil, nil
	}
	s := &segmenter{context: c, channels: c.In.Channels, quick: t.quick, factor: t.factor}
	s.segment = int(c.In.Rate*t.segment/1000 + .5)
	s.search = int(c.In.Rate*t.search/1000 + .5)
	s.fade = int(max(c.In.Rate*t.overlap/1000+4.5, 16)) &^ 7 // A multiple of 8 makes the comparison faster.
	if s.fade*2 > s.segment {
		s.fade -= 8
	}
	if s.fade*2 > s.segment {
		return nil, errors.New("the sample rate is too low for these lengths")
	}
	s.tail = make([]float32, s.fade*s.channels)
	s.needed = max(int(math.Ceil(t.factor*float64(s.segment-s.fade)))+s.fade, s.segment) + s.search
	s.in.Zeros(s.search / 2 * s.channels)

	if t.resample {
		c.Out.Rate = c.In.Rate / t.factor
	}
	if c.In.Length != effect.UnknownLength {
		c.KeepLength()
		c.Out.Length = s.scale(c.In.Frames()) * int64(s.channels)
	}
	return effect.Together(s), nil
}

// segmenter divides the sound into segments, moves them, and joins them again. It selects positions where the sound of the
// two segments is almost equal. All lengths are numbers of frames.
type segmenter struct {
	context  *effect.Context
	channels int
	quick    bool
	factor   float64
	segment  int // The length of a segment.
	search   int // The number of positions to examine.
	fade     int // The length of the overlap of two segments.
	needed   int // The length of the input to make one segment.

	in, out       dsp.FIFO[float32]
	tail          []float32 // The end of the last segment.
	segments      int       // The number of segments that are complete.
	skipped       int       // The length of the input that the segments used.
	read, written int64
	drained       bool
}

// scale returns the length of the output.
//
// Parameters:
//   - frames: the length of the input.
func (s *segmenter) scale(frames int64) int64 { return int64(float64(frames)/s.factor + .5) }

// difference returns the sum of the squares of the differences. If the sum reaches a limit, the calculation stops there.
//
// Parameters:
//   - a, b: the signals. Their length is a multiple of 8.
//   - limit: the limit.
func difference(a, b []float32, limit float32) float32 {
	var sum float32
	for len(a) >= 8 && len(b) >= 8 && sum < limit {
		x, y := a[:8], b[:8]
		for i := range x {
			d := x[i] - y[i]
			sum += float32(d * d)
		}
		a, b = a[8:], b[8:]
	}
	return sum
}

// bestPosition finds the position where the subsequent segment is almost the same as the end of the last segment.
//
// Parameters:
//   - in: the input.
func (s *segmenter) bestPosition(in []float32) int {
	best := 0
	if s.quick {
		best = (s.search + 1) / 2
	}
	least := float32(math.Inf(1))
	examine := func(position int) {
		if d := difference(in[position*s.channels:][:len(s.tail)], s.tail, least); d < least {
			least, best = d, position
		}
	}
	examine(best)
	if !s.quick {
		for i := 1; i < s.search; i++ {
			examine(i)
		}
		return best
	}
	for step := 64; step > 0; step /= 4 {
		center := best
		for _, direction := range [...]int{-step, step} {
			for j := 1; j < 4 || step == 64; j++ {
				position := center + direction*j
				if position < 0 || position >= s.search {
					break
				}
				examine(position)
			}
		}
	}
	return best
}

// process makes all segments that are possible with the input until now.
func (s *segmenter) process() {
	for s.in.Len() >= s.needed*s.channels {
		in := s.in.Peek()
		out := s.out.Extend((s.segment - s.fade) * s.channels)
		offset := s.search / 2
		if s.segments == 0 {
			copy(out[:len(s.tail)], in[offset*s.channels:])
		} else {
			offset = s.bestPosition(in)
			s.join(out, in[offset*s.channels:])
		}
		in = in[offset*s.channels:][:s.segment*s.channels]
		copy(out[len(s.tail):], in[len(s.tail):len(in)-len(s.tail)])
		copy(s.tail, in[len(in)-len(s.tail):])

		s.segments++
		position := int(float64(s.factor*float64(s.segments*(s.segment-s.fade))) + .5)
		s.in.Next((position - s.skipped) * s.channels)
		s.skipped = position
	}
}

// join changes the level of the last segment to zero, and that of the subsequent segment to the full level.
//
// Parameters:
//   - out: the destination.
//   - in: the start of the subsequent segment.
func (s *segmenter) join(out, in []float32) {
	step := 1 / float32(s.fade)
	for i := range s.fade {
		level := step * float32(i)
		for j := i * s.channels; j < (i+1)*s.channels; j++ {
			out[j] = float32(s.tail[j]*(1-float32(level))) + float32(in[j]*level)
		}
	}
}

// store writes the samples that are complete and returns their number.
//
// Parameters:
//   - out: the destination.
func (s *segmenter) store(out []int32) int {
	n := min(len(out)/s.channels*s.channels, s.out.Len())
	for i, v := range s.out.Next(n) {
		out[i] = effect.FromFloat32(v, &s.context.Clips)
	}
	s.written += int64(n / s.channels)
	return n
}

// Flow implements [effect.Processor].
func (s *segmenter) Flow(in, out []int32) (int, int, error) {
	n := s.store(out)
	if s.out.Len() > 0 {
		return 0, n, nil
	}
	values := s.in.Extend(len(in))
	for i, v := range in {
		values[i] = effect.ToFloat32(v, &s.context.Clips)
	}
	s.read += int64(len(in) / s.channels)
	s.process()
	return len(in), n, nil
}

// Drain implements [effect.Drainer].
func (s *segmenter) Drain(out []int32) (int, error) {
	if !s.drained {
		s.drained = true
		missing := int(s.scale(s.read)-s.written) * s.channels
		for s.out.Len() < missing {
			s.in.Zeros(128 * s.channels)
			s.process()
		}
		s.out.Trim(s.out.Len() - missing)
	}
	return s.store(out), nil
}
