// Filter that removes silence
// Copyright (c) 2001 Heikki Leinonen
// Copyright (c) 2001 Chris Bagwell
// Copyright (c) 2003 Donnie Smith
// Copyright (c) 2014 Paul B Mahol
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

// Ported to Go from libavfilter/af_silenceremove.c;silenceremove_template.c in FFmpeg 9.1.

package sound

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "silenceremove", Description: "Remove silence.",
		Commands: avfilter.Only("start_mode", "start_threshold", "stop_mode", "stop_threshold"),
		Options: []string{"start_periods", "start_duration", "start_threshold", "start_silence", "start_mode",
			"stop_periods", "stop_duration", "stop_threshold", "stop_silence", "stop_mode", "detection", "window", "timestamp"},
		Inputs: avfilter.AudioPads, Outputs: avfilter.AudioPads, Timeline: avfilter.InternalTimeline, New: newSilenceRemover,
	})
}

// detection is a method to calculate the volume.
type detection int

const (
	detectMean detection = iota
	detectRMS
	detectPeak
	detectMedian
	detectPeakToPeak
	detectDeviation
)

// silenceOptions has the options for the start or for the end of the sound. The times are first in microseconds and then in
// samples.
type silenceOptions struct {
	periods   int
	duration  int64 // The time after which a change between sound and silence is important.
	threshold float64
	silence   int64 // The length of the silence to keep.
	all       bool  // All channels must have the new state, not only one of them.
}

// silenceEditor removes silence from samples with one format.
type silenceEditor interface {
	// inherit continues with the state of the editor before a command. The samples have the same type.
	inherit(previous silenceEditor)
	// edit returns the samples to keep.
	//
	// Parameters:
	//   - samples: the samples.
	//   - disabled: the option enable switched the filter off.
	edit(samples []byte, disabled bool) []byte
	// started tells if the editor found the start of the sound. After this, it does not remove samples at the start.
	started() bool
}

// silenceRemover removes silence at the start, in the middle, or at the end of the sound.
type silenceRemover struct {
	context     *avfilter.Context
	start, stop silenceOptions
	restart     bool // Look for the next silence after the end of a silence.
	detection   detection
	window      int64 // The length of the sound for one volume, first in microseconds and then in samples.
	keepTimes   bool  // Do not calculate new times for the frames.

	editor silenceEditor
	next   int64 // The time of the next output frame.
}

// newSilenceRemover makes the filter.
func newSilenceRemover(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	read := func(name string, low int, all bool) silenceOptions {
		return silenceOptions{
			periods: o.Int(name+"_periods", 0, low, 9000), duration: o.Duration(name+"_duration", 0),
			threshold: o.Float(name+"_threshold", 0, 0, math.MaxFloat64), silence: o.Duration(name+"_silence", 0),
			all: avutil.Choice(o, name+"_mode", boolChoice(all), map[string]int{"any": 0, "all": 1}) == 1,
		}
	}
	r := &silenceRemover{
		context: c, next: avutil.NoTimestamp,
		start: read("start", 0, false), stop: read("stop", -9000, true),
		detection: avutil.Choice(o, "detection", detectRMS, map[string]detection{"avg": detectMean, "rms": detectRMS,
			"peak": detectPeak, "median": detectMedian, "ptp": detectPeakToPeak, "dev": detectDeviation}),
		window:    o.Duration("window", 20000),
		keepTimes: avutil.Choice(o, "timestamp", 0, map[string]int{"write": 0, "copy": 1}) == 1,
	}
	if r.stop.periods < 0 {
		r.stop.periods, r.restart = -r.stop.periods, true
	}
	return r, nil
}

// boolChoice returns 1 for true and 0 for false.
func boolChoice(v bool) int {
	if v {
		return 1
	}
	return 0
}

// Negotiate implements [avfilter.Negotiator].
func (r *silenceRemover) Negotiate() error {
	r.context.SetCommon(avfilter.Formats{SampleFormats: avfilter.NewList(avutil.SampleFloat, avutil.SampleDouble)})
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (r *silenceRemover) ConfigureInput(in *avfilter.Link) error {
	for _, time := range []*int64{&r.window, &r.start.duration, &r.start.silence, &r.stop.duration, &r.stop.silence} {
		*time = avutil.Rescale(*time, int64(in.SampleRate), 1_000_000, avutil.RoundNearest)
	}
	r.window = max(1, r.window)
	if in.SampleFormat == avutil.SampleDouble {
		r.editor = newSilenceCutter[float64](r, in.Layout.Channels, -math.MaxFloat64)
	} else {
		r.editor = newSilenceCutter[float32](r, in.Layout.Channels, -math.MaxFloat32)
	}
	return nil
}

// Succeed implements [avfilter.Successor].
func (r *silenceRemover) Succeed(previous avfilter.Filter) {
	old := previous.(*silenceRemover)
	r.next = old.next
	r.editor.inherit(old.editor)
}

// Activate implements [avfilter.Activator].
func (r *silenceRemover) Activate() error { return r.context.Step(r.process, nil) }

// process removes silence from a frame. The result is nil if no samples remain.
//
// Parameters:
//   - frame: the frame.
func (r *silenceRemover) process(frame *avutil.Frame) (*avutil.Frame, error) {
	if r.stop.periods == 0 && r.start.periods == 0 {
		return frame, nil
	}
	if r.next == avutil.NoTimestamp {
		r.next = frame.PTS
	}
	if r.stop.periods > 0 || !r.editor.started() {
		defer frame.Release()
		samples := r.editor.edit(frame.Data[0], r.context.Disabled)
		if len(samples) == 0 {
			return nil, nil
		}
		out := r.context.Outputs[0].NewAudioFrame(len(samples) / (len(frame.Data[0]) / frame.Samples))
		copy(out.Data[0], samples)
		out.PTS = frame.PTS
		frame = out
	}
	if !r.keepTimes {
		frame.PTS = r.next
	}
	r.next += int64(frame.Samples)
	return frame, nil
}

// silenceCutter is the [silenceEditor] for one type of sample.
type silenceCutter[T float32 | float64] struct {
	start, stop silenceTracker[T]
	restart     bool
	heard       bool // There was a sound. The silence before it is not the end.
	out         []T
}

// newSilenceCutter makes the editor.
//
// Parameters:
//   - r: the filter.
//   - channels: the number of channels.
//   - lowest: the smallest number of the type.
func newSilenceCutter[T float32 | float64](r *silenceRemover, channels int, lowest T) *silenceCutter[T] {
	return &silenceCutter[T]{
		start: newSilenceTracker[T](r, &r.start, channels, lowest), stop: newSilenceTracker[T](r, &r.stop, channels, lowest),
		restart: r.restart,
	}
}

// inherit implements [silenceEditor].
func (s *silenceCutter[T]) inherit(previous silenceEditor) {
	old := previous.(*silenceCutter[T])
	s.heard, s.out = old.heard, old.out
	s.start.inherit(old.start)
	s.stop.inherit(old.stop)
}

// started implements [silenceEditor].
func (c *silenceCutter[T]) started() bool { return c.start.found < 0 }

// edit implements [silenceEditor].
func (c *silenceCutter[T]) edit(data []byte, disabled bool) []byte {
	samples, channels := avutil.View[T](data), c.start.channels
	if c.start.periods > 0 && (c.stop.periods == 0 || !c.started()) {
		c.out = c.out[:0]
		for ; len(samples) > 0; samples = samples[channels:] {
			c.cutStart(samples[:channels], disabled)
		}
		samples = c.out
	}
	if c.stop.periods > 0 {
		c.out = c.out[:0] // The function writes to samples that it does not need again.
		for ; len(samples) > 0; samples = samples[channels:] {
			c.cutStop(samples[:channels], disabled)
		}
	}
	return avutil.Bytes(c.out)
}

// cutStart processes one sample of each channel, and removes silence at the start.
//
// Parameters:
//   - samples: the samples.
//   - disabled: refer to [silenceEditor].
func (c *silenceCutter[T]) cutStart(samples []T, disabled bool) {
	t := &c.start
	if c.started() {
		c.out = append(c.out, samples...)
		return
	}
	samples, loud := t.add(samples)
	if t.keep < t.silence {
		t.keep++
	}
	if t.all && loud == t.channels || !t.all && loud > 0 {
		t.count++
	}
	if t.count > t.duration {
		t.count = 0
		if t.found++; t.found >= t.periods {
			if !disabled {
				// The last sample that FFmpeg writes here is the oldest one in the ring. The output must be the same.
				size := len(t.recent) / t.channels
				for i := t.keep - 1; i >= 0; i-- {
					position := (t.position - int(i) + size) % size
					c.out = append(c.out, t.recent[position*t.channels:][:t.channels]...)
				}
			}
			t.keep, t.found = 0, -1
		}
	}
	if c.started() || disabled {
		c.out = append(c.out, samples...)
	}
}

// cutStop processes one sample of each channel, and removes silence after a sound.
//
// Parameters:
//   - samples: the samples.
//   - disabled: refer to [silenceEditor].
func (c *silenceCutter[T]) cutStop(samples []T, disabled bool) {
	t := &c.stop
	samples, loud := t.add(samples)
	silent := t.all && loud == 0 || !t.all && loud < t.channels
	if !silent {
		c.heard = true
		if c.restart {
			t.found = 0
		}
	}
	if t.found >= 0 || disabled {
		if !silent {
			t.count = 0
		} else if c.heard {
			t.count++
		}
	} else if t.keep > 0 {
		c.out = append(c.out, samples...)
		t.keep--
	}
	if t.count > t.duration {
		t.count = 0
		if t.found++; t.found >= t.periods {
			t.keep, t.found = t.silence, -1
		}
	}
	if t.found >= 0 || disabled {
		c.out = append(c.out, samples...)
	}
}

// silenceTracker finds the changes between sound and silence.
type silenceTracker[T float32 | float64] struct {
	channels          int
	all               bool
	threshold         T
	periods           int
	duration, silence int64 // In samples.

	found int   // The number of periods that the tracker found, or -1 if it found all of them.
	count int64 // The number of samples since the last change.
	keep  int64 // The number of silent samples to keep.

	recent   []T // The last samples. The filter keeps some of them.
	position int // The position of the oldest sample.

	window         []T // The samples for the volume.
	oldest, length int
	meters         []volumeMeter[T] // One for each channel.
	fixed          bool             // The meters use the full length of the window also at the start.
}

// newSilenceTracker makes a tracker.
//
// Parameters:
//   - r: the filter.
//   - o: the options for the start or for the end.
//   - channels: the number of channels.
//   - lowest: the smallest number of the type.
func newSilenceTracker[T float32 | float64](r *silenceRemover, o *silenceOptions, channels int, lowest T) silenceTracker[T] {
	t := silenceTracker[T]{
		channels: channels, all: o.all, threshold: T(o.threshold), periods: o.periods, duration: o.duration, silence: o.silence,
		recent: make([]T, (int(o.silence)+1)*channels), window: make([]T, int(r.window)*channels),
		meters: make([]volumeMeter[T], channels),
	}
	for i := range t.meters {
		switch ring := (extremes[T]{values: make([]T, r.window)}); r.detection {
		case detectMean:
			t.meters[i] = &meanMeter[T]{}
		case detectRMS:
			t.meters[i] = &rmsMeter[T]{}
		case detectDeviation:
			t.meters[i] = &deviationMeter[T]{}
		case detectPeak:
			t.meters[i], t.fixed = &peakMeter[T]{ring}, true
		case detectMedian:
			ring.none, ring.strict = -1, true
			t.meters[i], t.fixed = &medianMeter[T]{ring}, true
		case detectPeakToPeak:
			ring.none = lowest
			t.meters[i], t.fixed = &peakToPeakMeter[T]{ring}, true
		}
	}
	return t
}

// inherit continues with the state of a different tracker. Only the threshold and the mode do not change.
//
// Parameters:
//   - previous: the other tracker.
func (t *silenceTracker[T]) inherit(previous silenceTracker[T]) {
	previous.threshold, previous.all = t.threshold, t.all
	*t = previous
}

// add measures the volume of the next sample of each channel.
//
// It returns the samples in the memory of the tracker, and the number of channels that are not silent.
//
// Parameters:
//   - samples: the samples.
func (t *silenceTracker[T]) add(samples []T) (kept []T, loud int) {
	kept = t.recent[t.position*t.channels:][:t.channels]
	copy(kept, samples)
	if t.position++; t.position*t.channels == len(t.recent) {
		t.position = 0
	}
	size := len(t.window) / t.channels
	t.length = min(t.length+1, size)
	length := t.length
	if t.fixed {
		length = size
	}
	window := t.window[t.oldest*t.channels:][:t.channels]
	for i, x := range kept {
		if t.meters[i].volume(x, window[i], length) > t.threshold {
			loud++
		}
		window[i] = x
	}
	if t.oldest++; t.oldest == size {
		t.oldest = 0
	}
	return kept, loud
}

// volumeMeter calculates the volume of the last samples of a channel.
type volumeMeter[T float32 | float64] interface {
	// volume adds a sample and returns the volume.
	//
	// Parameters:
	//   - x: the new sample.
	//   - old: the sample that leaves the window.
	//   - length: the number of samples in the window.
	volume(x, old T, length int) T
}

// meanMeter returns the mean of the absolute values.
type meanMeter[T float32 | float64] struct{ sum T }

// volume implements [volumeMeter].
func (m *meanMeter[T]) volume(x, old T, length int) T {
	m.sum = max(m.sum+absolute(x)-absolute(old), 0)
	return m.sum / T(length)
}

// rmsMeter returns the effective value.
type rmsMeter[T float32 | float64] struct{ sum T }

// volume implements [volumeMeter].
func (m *rmsMeter[T]) volume(x, old T, length int) T {
	m.sum = max(m.sum+T(x*x)-T(old*old), 0)
	return T(math.Sqrt(float64(m.sum / T(length))))
}

// deviationMeter returns the standard deviation.
type deviationMeter[T float32 | float64] struct{ sum, squares T }

// volume implements [volumeMeter].
func (m *deviationMeter[T]) volume(x, old T, length int) T {
	m.sum = m.sum + x - old
	m.squares = max(m.squares+T(x*x)-T(old*old), 0)
	variance := max(m.squares-T(T(m.sum*m.sum)/T(length)), 0) / T(length)
	return T(math.Sqrt(float64(variance)))
}

// absolute returns the absolute value.
//
// Parameters:
//   - x: the number.
func absolute[T float32 | float64](x T) T { return T(math.Abs(float64(x))) }

// extremes is a ring that keeps the samples which can become the largest one in the window. The values increase from back to
// front. The rules are not strictly correct, but the result must be the same as in FFmpeg.
type extremes[T float32 | float64] struct {
	values      []T
	front, back int
	none        T    // The value of an empty position.
	strict      bool // Keep values that are the same as the new one.
}

// beats tells if a new value removes a different value.
//
// Parameters:
//   - x: the new value.
//   - other: the other value.
func (e *extremes[T]) beats(x, other T) bool { return x > other || !e.strict && x == other }

// add adds a value to the ring.
//
// Parameters:
//   - x: the new value.
//   - old: the value that leaves the window.
func (e *extremes[T]) add(x, old T) {
	// before returns the position before a position.
	before := func(position int) int {
		if position == 0 {
			return len(e.values) - 1
		}
		return position - 1
	}
	empty := e.front == e.back && e.values[e.front] == e.none
	if !empty && old == e.values[e.front] {
		e.values[e.front] = e.none
		if e.back != e.front {
			e.front = before(e.front)
		}
		empty = e.front == e.back
	}
	if !empty && e.beats(x, e.values[e.front]) {
		for e.values[e.front] = e.none; e.front != e.back; e.values[e.front] = e.none {
			e.front = before(e.front)
		}
		empty = true
	}
	for !empty && e.beats(x, e.values[e.back]) {
		e.values[e.back] = e.none
		if empty = e.back == e.front; !empty {
			e.back = (e.back + 1) % len(e.values)
		}
	}
	if !empty {
		e.back = before(e.back)
	}
	e.values[e.back] = x
}

// peakMeter returns the largest absolute value.
type peakMeter[T float32 | float64] struct{ extremes[T] }

// volume implements [volumeMeter].
func (m *peakMeter[T]) volume(x, old T, _ int) T {
	m.add(absolute(x), absolute(old))
	return m.values[m.front]
}

// medianMeter returns the value in the middle of the ring.
type medianMeter[T float32 | float64] struct{ extremes[T] }

// volume implements [volumeMeter].
func (m *medianMeter[T]) volume(x, old T, length int) T {
	m.add(absolute(x), absolute(old))
	return m.values[(m.back+((m.front-m.back+length)%length+1)/2)%length]
}

// peakToPeakMeter returns the difference between the largest sample and the newest one, plus the size of the newest one.
type peakToPeakMeter[T float32 | float64] struct{ extremes[T] }

// volume implements [volumeMeter].
func (m *peakToPeakMeter[T]) volume(x, old T, _ int) T {
	m.add(x, old)
	return absolute(x) + absolute(m.values[m.front]-x)
}
