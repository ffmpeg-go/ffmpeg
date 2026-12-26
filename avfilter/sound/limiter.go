// Limiter that knows the next samples
// Copyright (c) 2001-2010 Krzysztof Foltman, Markus Schmidt, Thor Harald Johansen and others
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

// Ported to Go from libavfilter/af_alimiter.c in FFmpeg 9.1.

package sound

import (
	"errors"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "alimiter", Description: "Audio lookahead limiter.",
		Commands: avfilter.Except("attack"),
		Options:  []string{"level_in", "level_out", "limit", "attack", "release", "asc", "asc_level", "level", "latency"},
		Inputs:   []avfilter.Pad{{Name: "main", Type: avutil.MediaAudio}}, Outputs: avfilter.AudioPads,
		Timeline: avfilter.GenericTimeline, New: newLimiter,
	})
}

// limiter keeps the sound below a limit. It delays the sound for a short time, and decreases the volume slowly before each
// loud sample.
type limiter struct {
	context           *avfilter.Context
	levelIn, levelOut float64
	limit             float64
	attack, release   float64 // The times in seconds.
	auto, latency     bool
	autoRelease       bool // Do not set the gain to its target at each peak.

	channels int
	rate     float64 // The number of samples for a full release.
	limiterMemory
}

// limiterMemory is the part of a [limiter] that changes with each frame.
type limiterMemory struct {
	buffer   []float64
	position int // The position of the next sample in the buffer.

	gain  float64 // The present gain.
	delta float64 // The change of the gain for each sample.

	// These rings contain the positions of the peaks, and the changes of the gain after them.
	peaks       []int
	changes     []float64
	first, used int

	trim, pad       int // The numbers of samples to remove at the start and to add at the end.
	frames          []limiterFrame
	nextIn, nextOut int64
}

// limiterFrame has the properties of an input frame.
type limiterFrame struct {
	pts     int64
	samples int
}

// newLimiter makes the filter.
func newLimiter(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	l := &limiter{
		context: c, limiterMemory: limiterMemory{gain: 1, nextIn: avutil.NoTimestamp, nextOut: avutil.NoTimestamp},
		levelIn: o.Float("level_in", 1, 0.015625, 64), levelOut: o.Float("level_out", 1, 0.015625, 64),
		limit:  o.Float("limit", 1, 0.0625, 1),
		attack: o.Float("attack", 5, 0.1, 80) / 1000, release: o.Float("release", 50, 1, 8000) / 1000,
		autoRelease: o.Bool("asc", false), auto: o.Bool("level", true), latency: o.Bool("latency", false),
	}
	// The level has no effect in FFmpeg 9.1, because the sign of the factor in the formula is wrong.
	o.Float("asc_level", 0.5, 0, 1)
	return l, nil
}

// Negotiate implements [avfilter.Negotiator].
func (l *limiter) Negotiate() error {
	l.context.SetCommon(avfilter.Formats{SampleFormats: avfilter.NewList(avutil.SampleDouble)})
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (l *limiter) ConfigureInput(in *avfilter.Link) error {
	l.channels = in.Layout.Channels
	size := int(float64(float64(in.SampleRate)*l.attack) * float64(l.channels))
	size -= size % l.channels
	if size == 0 {
		return errors.New("the attack is too short")
	}
	l.rate = float64(float64(in.SampleRate) * l.release)
	l.buffer, l.peaks, l.changes = make([]float64, size), make([]int, size+1), make([]float64, size+1)
	for i := range l.peaks {
		l.peaks[i] = -1
	}
	if l.latency {
		l.trim = size/l.channels - 1
		l.pad = l.trim
	}
	return nil
}

// peak returns the largest absolute value of samples.
//
// Parameters:
//   - samples: one sample of each channel.
func peak(samples []float64) float64 {
	largest := 0.
	for _, x := range samples {
		if size := math.Abs(x); size > largest {
			largest = size
		}
	}
	return largest
}

// at returns the samples in the buffer at a position.
func (l *limiter) at(position int) []float64 { return l.buffer[position:][:l.channels] }

// distance returns the number of samples between two positions in the buffer, as a number for a division.
//
// Parameters:
//   - from, to: the positions.
func (l *limiter) distance(from, to int) float64 {
	return float64((len(l.buffer) - from + to) % len(l.buffer) / l.channels)
}

// slot returns the index of an entry in the rings of the peaks.
//
// Parameters:
//   - i: the number of the entry.
func (l *limiter) slot(i int) int { return (l.first + i) % len(l.buffer) }

// recovery returns the change of the gain that is necessary to get back to the full volume.
//
// Parameters:
//   - gain: the gain at the start.
func (l *limiter) recovery(gain float64) float64 { return (1 - gain) / l.rate }

// plan adds a loud sample to the plan.
//
// Parameters:
//   - loudest: the largest absolute value of the sample.
func (l *limiter) plan(loudest float64) {
	target := l.limit / loudest
	recovery := l.recovery(min(target, 1))
	if delta := float64((target - l.gain) / float64(len(l.buffer)) * float64(l.channels)); delta < l.delta {
		// This peak is more important than all peaks before it.
		l.delta = delta
		l.peaks[0], l.peaks[1] = l.position, -1
		l.changes[0] = recovery
		l.first, l.used = 0, 1
		return
	}
	for i := range l.used {
		slot, before := l.slot(i), 0.
		if l.peaks[slot] >= 0 {
			before = peak(l.at(l.peaks[slot]))
		}
		change := (target - l.limit/before) / l.distance(l.peaks[slot], l.position)
		if change < l.changes[slot] {
			// The peaks after this one are not important.
			l.changes[slot] = change
			next := l.slot(i + 1)
			l.peaks[next], l.changes[next] = l.position, recovery
			l.peaks[l.slot(i+2)] = -1
			l.used = i + 2
			return
		}
	}
}

// arrive changes the gain when a peak leaves the buffer.
//
// Parameters:
//   - position: the position of the peak.
//   - loudest: the largest absolute value of the peak.
func (l *limiter) arrive(position int, loudest float64) {
	if l.autoRelease {
		l.delta = l.recovery(l.gain)
		if l.used > 1 {
			next := l.peaks[l.slot(1)]
			l.delta = min(l.delta, (l.limit/peak(l.at(next))-l.gain)/l.distance(position, next))
		}
	} else {
		l.delta = l.changes[l.first]
		l.gain = l.limit / loudest
	}
	l.used--
	l.peaks[l.first] = -1
	l.first = l.slot(1)
}

// correct keeps the gain in its limits and removes very small differences.
func (l *limiter) correct() {
	const tiny = 0.0000000000001
	if l.gain > 1 {
		l.gain, l.delta = 1, 0
		l.first, l.used = 0, 0
		l.peaks[0] = -1
	}
	if l.gain <= 0 {
		l.gain = tiny
		l.delta = l.recovery(l.gain)
	}
	if 1-l.gain < tiny {
		l.gain = 1
	}
	if math.Abs(l.delta) < tiny/10 {
		l.delta = 0
	}
}

// process writes the delayed samples.
//
// Parameters:
//   - samples: the new samples. The function replaces them.
func (l *limiter) process(samples []float64) {
	level := 1.
	if l.auto {
		level = 1 / l.limit
	}
	for ; len(samples) > 0; samples = samples[l.channels:] {
		frame := samples[:l.channels]
		newest := l.at(l.position)
		for c, x := range frame {
			newest[c] = float64(x * l.levelIn)
		}
		if loudest := peak(newest); loudest > l.limit {
			l.plan(loudest)
		}

		position := (l.position + l.channels) % len(l.buffer)
		oldest := l.at(position)
		l.gain += l.delta
		for c, x := range oldest {
			frame[c] = float64(x * l.gain)
		}
		if position == l.peaks[l.first] {
			l.arrive(position, peak(oldest))
		}
		l.correct()
		for c, x := range frame {
			frame[c] = float64(max(-l.limit, min(l.limit, x)) * level * l.levelOut)
		}
		l.position = position
	}
}

// Succeed implements [avfilter.Successor].
func (l *limiter) Succeed(previous avfilter.Filter) {
	l.limiterMemory = previous.(*limiter).limiterMemory
}

// FilterFrame implements [avfilter.FrameFilter].
func (l *limiter) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	if err := frame.MakeWritable(); err != nil {
		frame.Release()
		return err
	}
	l.process(avutil.View[float64](frame.Data[0]))
	l.frames = append(l.frames, limiterFrame{frame.PTS, frame.Samples})

	trim := min(frame.Samples, l.trim)
	l.trim -= trim
	if trim == frame.Samples {
		frame.Release()
		return nil
	}
	pts := frame.PTS
	if trim > 0 {
		frame.Trim(trim, frame.Samples-trim, in.TimeBase)
	}
	// The output frame gets the time of the oldest input frame. If the input is continuous, the output is also continuous.
	source := l.frames[0]
	l.frames = append(l.frames[:0], l.frames[1:]...)
	frame.PTS = source.pts
	if l.nextOut != avutil.NoTimestamp && pts != l.nextOut && l.nextIn != avutil.NoTimestamp && source.pts == l.nextIn {
		frame.PTS = l.nextOut
	}
	duration := func(samples int) int64 {
		return avutil.RescaleTime(int64(samples), in.TimeBase, avutil.Rational{Num: 1, Den: in.SampleRate})
	}
	l.nextIn, l.nextOut = source.pts+duration(source.samples), frame.PTS+duration(frame.Samples)
	return l.context.Outputs[0].Push(frame)
}

// RequestFrame implements [avfilter.Requester]. After the end of the input, it sends the samples that remain.
func (l *limiter) RequestFrame(out *avfilter.Link) error {
	in := l.context.Inputs[0]
	err := in.RequestFrame()
	if err != io.EOF || l.pad == 0 {
		return err
	}
	frame := out.NewAudioFrame(min(1024, l.pad))
	clear(frame.Data[0])
	l.pad -= frame.Samples
	frame.PTS = l.nextIn
	return l.FilterFrame(in, frame)
}
