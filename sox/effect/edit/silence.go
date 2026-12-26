// Silence effect for SoX
//
// Copyright (C) 2001 Heikki Leinonen (heilei@iki.fi)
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

// Ported to Go from src/silence.c in sox_ng 14.9.0.1.

package edit

import (
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"

	"github.com/avsuite-go/ffmpeg/sox/effect"
)

func init() {
	effect.Register(&effect.Descriptor{Name: "silence", New: newSilence,
		Usage: "[-l] above_periods [duration threshold[d|%]] [below_periods duration threshold[d|%]]"})
}

// detector finds the periods that are above or below a level.
type detector struct {
	text      string // The minimum duration.
	threshold float64
	unit      byte // 'd' for decibels or '%' for percent.
	periods   int  // The number of periods to find.

	duration int     // The minimum duration in samples of all channels together.
	limit    float64 // The smallest level that is above the threshold, as a sample.
	found    int
	held     []int32 // The samples of the current period.
}

// parseDetector reads the minimum duration and the threshold.
//
// Parameters:
//   - args: the two arguments.
func parseDetector(args []string) (detector, error) {
	d := detector{text: args[0], unit: '%'}
	if _, rest, err := effect.ParseCount(args[0], 0); err != nil || rest != "" {
		return d, fmt.Errorf("the duration %q is not correct", args[0])
	}
	value, unit, ok := effect.ScanNumber(args[1])
	if d.threshold = value; len(unit) == 1 {
		d.unit = unit[0]
	}
	switch {
	case !ok || len(unit) > 1 || d.unit != '%' && d.unit != 'd':
		return d, fmt.Errorf("the threshold %q is not correct", args[1])
	case d.unit == '%' && (value < 0 || value > 100):
		return d, fmt.Errorf("the threshold %q must be from 0%% to 100%%", args[1])
	case d.unit == 'd' && value >= 0:
		return d, fmt.Errorf("the threshold %q must be less than 0 dB", args[1])
	}
	return d, nil
}

// start calculates the values that depend on the input signal.
//
// Parameters:
//   - signal: the input signal.
func (d *detector) start(signal *effect.Signal) error {
	frames, _, err := effect.ParseCount(d.text, signal.Rate)
	if err != nil {
		return err
	}
	if frames > math.MaxInt32 {
		return fmt.Errorf("the duration %q is too long", d.text)
	}
	d.duration = int(frames) * signal.Channels

	// Only the bits that contain information are important. A larger sample is never below the threshold if a smaller one
	// is above it, thus one limit replaces the calculation for each sample.
	mask := int32(-1) << (32 - min(max(signal.Precision, 1), 32))
	d.limit = float64(sort.Search(effect.MaxSample, func(sample int) bool {
		level := float64(int32(sample)&mask) / effect.MaxSample
		if d.unit == 'd' {
			return 20*math.Log10(level) > d.threshold
		}
		return level*100 > d.threshold
	}))
	return nil
}

// hold adds samples to the current period. It returns true if the period is long enough.
//
// Parameters:
//   - samples: the samples.
func (d *detector) hold(samples []int32) bool {
	d.held = append(d.held, samples...)
	return len(d.held) >= d.duration
}

// silence is the effect "silence".
type silence struct {
	above, below detector
	leave        bool // Keep the start of each silent period.
	restart      bool // Start again after a silent period.
}

// newSilence makes the effect "silence".
func newSilence(args []string) (effect.Effect, error) {
	a := effect.Arguments{List: args}
	any := detector{text: "0", unit: '%'} // This finds each sample that is not zero.
	s := &silence{leave: a.Flag("-l"), above: any, below: any}
	if args = a.List; len(args) == 0 {
		return nil, effect.ErrUsage
	}
	periods, err := strconv.Atoi(args[0])
	if err != nil || periods < 0 {
		return nil, fmt.Errorf("the number of periods %q is not correct", args[0])
	}
	if args = args[1:]; periods > 0 {
		if len(args) < 2 {
			return nil, effect.ErrUsage
		}
		if s.above, err = parseDetector(args); err != nil {
			return nil, err
		}
		s.above.periods, args = periods, args[2:]
	}
	if len(args) == 0 {
		return s, nil
	}
	if len(args) != 3 {
		return nil, effect.ErrUsage
	}
	periods, err = strconv.Atoi(args[0])
	if err != nil {
		return nil, fmt.Errorf("the number of periods %q is not correct", args[0])
	}
	if s.below, err = parseDetector(args[1:]); err != nil {
		return nil, err
	}
	s.restart = periods < 0
	s.below.periods = max(periods, -periods, 1) // SoX uses 0 as 1.
	return s, nil
}

// Start implements [effect.Effect].
func (s *silence) Start(c *effect.Context) ([]effect.Processor, error) {
	c.Out.Length, c.Out.Precision = effect.UnknownLength, c.In.Precision
	for _, d := range []*detector{&s.above, &s.below} {
		if err := d.start(&c.In); err != nil {
			return nil, err
		}
	}
	size := c.In.Rate / 50 * float64(c.In.Channels)
	if size < 1 || size > 1<<30 {
		return nil, fmt.Errorf("the sample rate %g Hz is not possible for this effect", c.In.Rate)
	}
	return effect.Together(&silencer{
		silence: s, channels: c.In.Channels, copies: s.above.periods == 0, squares: make([]float64, int(size)),
	}), nil
}

// silencer is the processor for the effect "silence". It ignores the input until the sound is above a level. Then it copies
// the input until the sound is below a level.
type silencer struct {
	*silence
	channels int
	copies   bool    // The processor copies the input.
	stopped  bool    // There is no more output.
	ready    []int32 // Samples from a detector that are not written.

	squares []float64 // The squares of the last samples.
	place   int       // The position of the oldest square.
	sum     float64   // The sum of the squares.
}

// loud counts the samples of a frame for which the mean level of the last 20 ms is above a limit. It does not change the
// state, thus each channel replaces the same old sample.
//
// Parameters:
//   - frame: the samples.
//   - limit: the limit.
func (s *silencer) loud(frame []int32, limit float64) int {
	count := 0
	for _, v := range frame {
		sum := s.sum - s.squares[s.place]
		sum += float64(float64(v) * float64(v))
		if math.Sqrt(sum/float64(len(s.squares))) >= limit {
			count++
		}
	}
	return count
}

// update puts the samples of a frame in the list of the squares.
//
// Parameters:
//   - frame: the samples.
func (s *silencer) update(frame []int32) {
	for _, v := range frame {
		square := float64(float64(v) * float64(v))
		s.sum -= s.squares[s.place]
		s.sum += square
		s.squares[s.place] = square
		if s.place++; s.place == len(s.squares) {
			s.place = 0
		}
	}
}

// release moves the samples of a detector to the output.
//
// Parameters:
//   - d: the detector.
func (s *silencer) release(d *detector) {
	s.ready = append(s.ready[:0], d.held...)
	d.held = d.held[:0]
}

// skip examines a frame while there is no output.
//
// Parameters:
//   - frame: the samples.
func (s *silencer) skip(frame []int32) {
	d := &s.above
	loud := s.loud(frame, d.limit) > 0
	s.update(frame)
	if !loud {
		d.held = d.held[:0]
		return
	}
	if d.hold(frame) {
		if d.found++; d.found >= d.periods {
			s.release(d)
			s.copies = true
		}
		d.held = d.held[:0]
	}
}

// silent examines a frame while there is output, if the sound is below the level.
//
// Parameters:
//   - frame: the samples.
func (s *silencer) silent(frame []int32) {
	d := &s.below
	s.update(frame)
	if !d.hold(frame) {
		return
	}
	d.found++
	switch {
	case d.found < d.periods:
		s.release(d)
	case s.restart:
		d.held, d.found, s.above.found = d.held[:0], 0, 0
		clear(s.squares)
		s.place, s.sum = 0, 0
		s.copies = false
	default:
		d.held = d.held[:0]
		s.stopped = true
	}
}

// Flow implements [effect.Processor].
func (s *silencer) Flow(in, out []int32) (read, written int, err error) {
	for {
		n := copy(out[written:], s.ready)
		written, s.ready = written+n, s.ready[n:]
		if s.stopped {
			return read, written, io.EOF
		}
		if len(s.ready) > 0 || read == len(in) || len(out)-written < s.channels {
			return read, written, nil
		}
		frame := in[read:][:s.channels]
		switch {
		case !s.copies:
			s.skip(frame)
		case s.below.periods == 0:
			n := min(len(in)-read, len(out)-written)
			copy(out[written:], in[read:][:n])
			read, written = read+n, written+n
			continue
		case s.loud(frame, s.below.limit) == s.channels:
			if len(s.below.held) > 0 && !s.leave {
				s.release(&s.below)
				continue // Examine the frame again after this.
			}
			s.update(frame)
			written += copy(out[written:], frame)
		default:
			if s.leave {
				written += copy(out[written:], frame)
			}
			s.silent(frame)
		}
		read += s.channels
	}
}

// Drain implements [effect.Drainer]. The silence at the end was too short to remove it.
func (s *silencer) Drain(out []int32) (int, error) {
	if s.copies && !s.stopped && !s.leave && len(s.ready) == 0 {
		s.release(&s.below)
	}
	n := copy(out, s.ready)
	s.ready = s.ready[n:]
	return n, nil
}
