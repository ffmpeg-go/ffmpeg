// The sounds of an SBaGen script
// Copyright (c) 2011 Nicolas George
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

//
// Ported to Go from libavformat/sbgdec.c in FFmpeg 9.1.

package sbg

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

const day = 24 * 60 * 60 * second

// event is the start of a tone set. The next event follows the last one again after one or more days.
type event struct {
	time         int64
	start, count int // The sounds in the script.
	fade         fade

	// The sounds do not change between the times steady and change. They change to the next event between change and next.
	steady, change, next int64
}

// resolveTimes changes the times of all lines to times after the start of the day, in an order that does not decrease.
//
// Parameters:
//   - in: the input, for warnings.
func (s *script) resolveTimes(in *avformat.Input) error {
	relatives := 0
	for _, e := range s.entries {
		if e.kind == fromNow {
			relatives++
		}
	}
	now := int64(0)
	switch {
	case relatives == len(s.entries):
		if s.start != avutil.NoTimestamp {
			in.Warn("Start time ignored in a purely relative script.")
		}
	case relatives == 0 && s.start != avutil.NoTimestamp || s.startAtFirst:
		if s.start == avutil.NoTimestamp {
			s.start = s.entries[0].time
		}
		now = s.start
	default:
		in.Warn("Scripts with mixed absolute and relative timestamps can give unexpected results (pause, seeking, time zone change).")
		hours, minutes, seconds := time.Now().Clock()
		now = int64(hours*3600+minutes*60+seconds) * second
		for i := range s.entries {
			if e := &s.entries[i]; e.kind == fromNow {
				e.time += now
			}
		}
	}
	if s.start == avutil.NoTimestamp {
		s.start = now
		if s.startAtFirst && len(s.entries) > 0 {
			s.start = s.entries[0].time
		}
	}
	if _, err := add(s.start, s.duration); err != nil {
		return err
	}

	// A time that is smaller than the previous one is on the next day.
	previous, offset := now, int64(0)
	for i := range s.entries {
		e := &s.entries[i]
		at, err := add(e.time, offset)
		if err != nil {
			return err
		}
		if at < previous {
			offset += day
			at += day
		}
		previous, e.time = at, at
	}
	return nil
}

// expander replaces blocks with their tone sets.
type expander struct {
	*script
	events []event
	most   int // The largest number of events.
}

// add adds the events for a line.
//
// Parameters:
//   - e: the line.
//   - base: the start of the block with the line.
func (x *expander) add(e *entry, base int64) error {
	if e.locked {
		return fmt.Errorf("the definition %q contains itself: %w", e.name, avutil.ErrInvalidData)
	}
	at, err := add(base, e.time)
	if err != nil {
		return err
	}
	d, found := x.definitions[e.name]
	if !found {
		return fmt.Errorf("the tone set %q is not defined: %w", e.name, avutil.ErrInvalidData)
	}
	if !d.isBlock {
		if len(x.events) >= x.most {
			return fmt.Errorf("too many events: %w", avutil.ErrInvalidData)
		}
		x.events = append(x.events, event{time: at, start: d.start, count: d.count, fade: e.fade})
		return nil
	}
	e.locked = true
	for i := range d.count {
		if err := x.add(&x.blockEntries[d.start+i], at); err != nil {
			return err
		}
	}
	e.locked = false
	return nil
}

// expand returns the events of the script.
//
// Parameters:
//   - most: the largest number of events.
func (s *script) expand(most int) ([]event, error) {
	x := expander{script: s, most: most}
	for i := range s.entries {
		if err := x.add(&s.entries[i], 0); err != nil {
			return nil, err
		}
	}
	if len(x.events) == 0 {
		return nil, fmt.Errorf("the script has no events: %w", avutil.ErrInvalidData)
	}
	return x.events, nil
}

// setPeriods calculates the times of the changes. SBaGen repeats the events after a full number of days. Thus there is also a
// change from the last event to the first one.
//
// Parameters:
//   - events: the events, in the order of their times.
//   - half: one half of the time for a change.
//   - rate: the sample rate, which is the unit of the results.
//
// The first event of the result is the last one from the previous period.
func setPeriods(events []event, half int64, rate int) ([]event, error) {
	count := len(events)
	period := events[count-1].time - events[0].time
	if period < 0 {
		return nil, errTooLarge
	}
	period = max((period+day-1)/day*day, day)
	// following returns the event after an event, and the time to add to its times.
	following := func(i int) (*event, int64) {
		if i+1 < count {
			return &events[i+1], 0
		}
		return &events[0], period
	}
	for i := range events {
		e := &events[i]
		e.steady, e.change = e.time, e.time
		if after, offset := following(i); e.fade.slide == 0 {
			var err error
			if e.change, err = add(after.time, offset); err != nil {
				return nil, err
			}
		}
	}
	for i := range events {
		e := &events[i]
		after, offset := following(i)
		if e.fade.slide == 0 {
			e.change = max(e.steady, e.change-half)
			after.steady = min(after.change, after.steady+half)
		}
		e.next = after.steady + offset
	}

	before := events[count-1]
	if _, err := add(before.steady, -period); err != nil {
		return nil, err
	}
	for _, at := range []*int64{&before.steady, &before.change, &before.next} {
		*at -= period
	}
	events = slices.Insert(events, 0, before)
	for i := range events {
		for _, at := range []*int64{&events[i].steady, &events[i].change, &events[i].next} {
			*at = avutil.Rescale(*at, int64(rate), second, avutil.RoundNearest)
		}
	}
	return events, nil
}

// These are the types of the intervals.
const (
	sineWave  = 'S' | 'I'<<8 | 'N'<<16 | 'E'<<24
	pinkNoise = 'N' | 'O'<<8 | 'I'<<16 | 'S'<<24
)

// These are masks for the channels of an interval.
const (
	leftOnly  = 1
	rightOnly = 2
	both      = leftOnly | rightOnly
)

// point is the state of a sound at the start or at the end of an interval.
type point struct {
	time                 int64
	frequency, amplitude int32
}

// interval is an instruction for the decoder. The frequency and the amplitude change at a constant speed.
type interval struct {
	kind, channels uint32
	from, to       point
	phase          uint32 // The start of the wave, or the number of an interval with the flag samePhase.
}

// samePhase is the flag of an interval that continues the phase of an earlier one.
const samePhase = 1 << 31

// isConstant tells if the sound does not change.
func (v *interval) isConstant() bool {
	return v.from.frequency == v.to.frequency && v.from.amplitude == v.to.amplitude
}

// generator makes the intervals from the events.
type generator struct {
	in        *avformat.Input
	sounds    []sound
	rate      int
	intervals []interval
}

// add adds an interval, or makes the previous interval of the sound longer if the sound does not change. It returns the number
// of the interval.
//
// Parameters:
//   - kind: the type of the interval.
//   - channels: the mask of the channels.
//   - previous: the number of the previous interval of the sound, or -1.
//   - from, to: the start and the end.
func (g *generator) add(kind, channels uint32, previous int, from, to point) int {
	v := interval{kind: kind, channels: channels, from: from, to: to}
	if previous >= 0 {
		last := &g.intervals[previous]
		if last.kind == kind && last.channels == channels && last.isConstant() && v.isConstant() && last.to == from {
			last.to.time = to.time
			return previous
		}
		v.phase = uint32(previous) | samePhase
	}
	g.intervals = append(g.intervals, v)
	return len(g.intervals) - 1
}

// addBell adds the intervals of a bell. SBaGen decreases the volume exponentially each 50 ms. These intervals are almost the
// same.
//
// Parameters:
//   - from: the start.
//   - end: the time of the end.
func (g *generator) addBell(from point, end int64) {
	start, a := from.time, from.amplitude
	step := int64(g.rate / 20)
	for _, c := range []struct {
		steps  int64
		volume int32
	}{{2, a}, {4, a - a/4}, {8, a / 2}, {16, a / 4}, {25, a / 10}, {50, a / 80}, {75, 0}} {
		to := point{min(end, start+c.steps*step), from.frequency, c.volume}
		g.add(sineWave, both, -1, from, to)
		from = to
	}
}

// change adds the intervals for a change between two sounds of the same type.
//
// Parameters:
//   - start, end: the times.
//   - a, b: the sounds. The function keeps the numbers of the new intervals in the second one.
//   - begins: true if the first sound is silence and the sound b starts in the interval.
func (g *generator) change(start, end int64, a, b *sound, begins bool) error {
	if end <= start || a.volume == 0 && b.volume == 0 {
		return nil
	}
	switch a.kind {
	case silent:
	case sine:
		if a.beat == 0 && b.beat == 0 {
			b.left = g.add(sineWave, both, a.left, point{start, a.carrier, a.volume}, point{end, b.carrier, b.volume})
			b.right = b.left
			break
		}
		b.left = g.add(sineWave, leftOnly, a.left, point{start, a.carrier + a.beat/2, a.volume}, point{end, b.carrier + b.beat/2, b.volume})
		b.right = g.add(sineWave, rightOnly, a.right, point{start, a.carrier - a.beat/2, a.volume}, point{end, b.carrier - b.beat/2, b.volume})
	case bell:
		if begins {
			g.addBell(point{start, a.carrier, b.volume}, end)
		}
	case spin, noise:
		if a.kind == spin {
			g.in.Warn("Spinning noise not implemented, using pink noise instead.")
		}
		// The noise of FFmpeg is louder than the noise of SBaGen. The correct factor is the square root of 14/25.
		b.left = g.add(pinkNoise, both, a.left, point{start, 0, a.volume - a.volume/4}, point{end, 0, b.volume - b.volume/4})
		b.right = b.left
	default:
		return fmt.Errorf("a script that needs an audio file: %w", errUnsupported)
	}
	return nil
}

// addSteady adds the intervals of an event without a change.
//
// Parameters:
//   - e: the event.
func (g *generator) addSteady(e *event) error {
	for i := range e.count {
		s := &g.sounds[e.start+i]
		if err := g.change(e.steady, e.change, s, s, false); err != nil {
			return err
		}
	}
	return nil
}

// addTransition adds the intervals for the change from an event to the next one. A sound that can't become the other sound goes
// to silence in the first half, and the other one starts in the second half.
//
// Parameters:
//   - e, after: the events.
func (g *generator) addTransition(e, after *event) error {
	start, end := e.change, e.next
	middle := start>>1 + end>>1 + start&end&1 // This sum has no overflow.
	adapts := e.fade.slide|e.fade.out&after.fade.in == fadeAdapt
	// The intervals must be in the order of their start. Thus the second halves come after all others.
	for _, isSecondHalf := range []bool{false, true} {
		for i := range max(e.count, after.count) {
			var a, b, unused sound
			target := &unused
			if i < e.count {
				a = g.sounds[e.start+i]
			}
			if i < after.count {
				target = &g.sounds[after.start+i]
				b = *target
			}
			// Only for a slide, silence is a sound with the volume zero.
			if e.fade.slide != 0 && a.kind == silent {
				a = b
				a.volume = 0
			} else if e.fade.slide != 0 && b.kind == silent {
				b = a
				b.volume = 0
			}

			var err error
			isSame := a.kind == b.kind && a.kind != bell && (adapts || a.carrier == b.carrier && a.beat == b.beat)
			switch {
			case isSame && isSecondHalf:
				continue
			case isSame:
				err = g.change(start, end, &a, &b, false)
			case isSecondHalf:
				quiet := b
				quiet.volume = 0
				err = g.change(middle, end, &quiet, &b, true)
			default:
				quiet := a
				quiet.volume = 0
				if err = g.change(start, middle, &a, &quiet, false); err == nil {
					continue
				}
			}
			if err != nil {
				return err
			}
			target.left, target.right = b.left, b.right
		}
	}
	return nil
}

// generate makes the intervals.
//
// Parameters:
//   - events: the events from setPeriods.
func (g *generator) generate(events []event) error {
	for i := range g.sounds {
		g.sounds[i].left, g.sounds[i].right = -1, -1
	}
	for i := range events {
		after := &events[1] // The event after the last one is the first one. The event zero is a copy of the last one.
		if i+1 < len(events) {
			after = &events[i+1]
		}
		if err := errors.Join(g.addSteady(&events[i]), g.addTransition(&events[i], after)); err != nil {
			return err
		}
	}
	if len(g.intervals) == 0 {
		g.in.Warn("Completely silent script.")
	}
	return nil
}

// encode returns the intervals in the form that the decoder needs.
func (g *generator) encode() []byte {
	const mostBytes = 44
	order := binary.LittleEndian
	data := make([]byte, 0, 4+mostBytes*len(g.intervals))
	data = order.AppendUint32(data, uint32(len(g.intervals)))
	for _, v := range g.intervals {
		data = order.AppendUint64(data, uint64(v.from.time))
		data = order.AppendUint64(data, uint64(v.to.time))
		data = order.AppendUint32(data, v.kind)
		data = order.AppendUint32(data, v.channels)
		if v.kind == sineWave {
			data = order.AppendUint32(data, uint32(v.from.frequency))
			data = order.AppendUint32(data, uint32(v.to.frequency))
		}
		data = order.AppendUint32(data, uint32(v.from.amplitude))
		data = order.AppendUint32(data, uint32(v.to.amplitude))
		if v.kind == sineWave {
			data = order.AppendUint32(data, v.phase)
		}
	}
	return data
}
