// Tones of the QDM2 compatible decoder
//
// Copyright (c) 2003 Ewald Snel
// Copyright (c) 2005 Benjamin Larsson
// Copyright (c) 2005 Alex Beregszaszi
// Copyright (c) 2005 Roberto Togni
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

// Ported to Go from libavcodec/qdm2.c in FFmpeg 9.1.

package qdesign

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	durations     = 4    // The number of durations of a tone. A tone with duration i sounds for (32>>i) - 1 parts.
	mostStarts    = 1000 // The largest number of tones that a frame can start.
	mostTones     = 1000 // The number of tones that can sound at the same time.
	largestCode2  = 59
	sharpDuration = 3 // From this duration, and for high frequencies, the spectrum of a tone has only two numbers.
)

// toneStart describes a tone that a frame starts.
type toneStart struct {
	part      int
	channel   int
	frequency int // The frequency, with a precision that depends on the duration.
	exponent  int
	phase     int
}

// tone2 is a tone that sounds.
type tone2 struct {
	level              float32
	channel, frequency int
	shape              *[5]float32
	phase, phaseStep   int
	duration, time     int
	edge               int // 0 and 1 are for the lowest frequencies, and 3 is for high frequencies.
}

// edgeOffsets contains the positions of the two lowest numbers in the spectrum of a tone, for each edge. At the limit of the
// spectrum, the numbers fold back.
var edgeOffsets = [3][2]int{{1, 2}, {-1, 0}, {-1, -2}}

// toneState contains the tones of the decoder.
type toneState struct {
	exponents [6]int // The levels that the decoder adds to the level of each tone.
	starts    []toneStart

	// The lists for each duration are parts of starts. The decoder removes the tones that it started.
	pending [durations][]toneStart
	firsts  [durations]int // The index of the first tone with each duration, or a negative number.

	// active is a ring with the tones that sound.
	active     [mostTones]tone2
	start, end int
}

// readExponents reads the levels.
//
// Parameters:
//   - r: the bits.
func (t *toneState) readExponents(r *source) {
	for i := range t.exponents {
		t.exponents[i] = r.bits(6)
	}
}

// readTones reads the tones of a frame.
//
// Parameters:
//   - packets: the packets with tones.
func (d *decoder2) readTones(packets []packet2) bool {
	if len(packets) == 0 {
		return false
	}
	t := &d.tones
	t.starts = t.starts[:0]
	for i := range t.firsts {
		t.pending[i], t.firsts[i] = nil, -1
	}
	// The packets with the highest types come first.
	last := math.MaxInt
	for range packets {
		var p *packet2
		for i := range packets {
			if q := &packets[i]; q.kind < last && (p == nil || q.kind > p.kind) {
				p = q
			}
		}
		if p == nil {
			return false
		}
		last = p.kind
		r, ok := p.source()
		if !ok {
			return false
		}
		isSecond := p.kind >= secondTonePacket
		switch p.kind {
		case 17, 18, 19, 20, 21, 22, 23, 33, 34, 35, 36, 37, 38, 39:
			if duration := d.quality + 5 - p.kind&15; duration >= 0 && duration < durations {
				d.readToneStarts(duration, &r, isSecond)
			}
		case 31, 46:
			if p.kind == 46 {
				t.readExponents(&r)
			}
			for duration := range durations {
				d.readToneStarts(duration, &r, isSecond)
			}
		}
	}
	// The tones of one duration end at the start of the next duration that has tones.
	end := len(t.starts)
	for i := durations - 1; i >= 0; i-- {
		if t.firsts[i] >= 0 {
			t.pending[i] = t.starts[min(t.firsts[i], end):end]
			end = t.firsts[i]
		}
	}
	return true
}

// readToneStarts reads the tones with one duration. It stops at the end of the data or at an error.
//
// Parameters:
//   - duration: the duration.
//   - r: the bits.
//   - isSecond: true to use the second table for the levels.
func (d *decoder2) readToneStarts(duration int, r *source, isSecond bool) {
	t := &d.tones
	shift := durations - duration
	step := 1 << (d.timeShift - duration)
	table, amplitudes := d.codes.tones[shift], d.codes.amplitudes
	if isSecond {
		amplitudes = d.codes.smallAmplitudes
	}
	// distance reads the number of positions between two tones.
	distance := func() int {
		v := r.code(table)
		if v > largestCode2 {
			return 0
		}
		return r.long(v)
	}
	position, part, frequency := 0, 2, 1
	for ; r.left() > 0; frequency++ {
		if d.isType23 {
			n := distance()
			for ; n < 2; n = distance() { // The next tone starts later.
				if r.left() < 0 {
					return
				}
				count := 1 + 7*n
				position += count * step
				part += count << shift
				frequency = 1
			}
			frequency += n - 2
		} else {
			if step <= 2 {
				return
			}
			for frequency += distance(); frequency >= step-1; {
				frequency -= step - 2
				position += step
				part += 1 << shift
			}
		}
		if position >= d.groupSize || frequency>>shift >= len(exponentGroups) {
			return
		}
		channel, isStereo := 0, false
		if d.channels > 1 {
			channel, isStereo = r.bits(1), r.flag()
		}
		exponent := max(r.code(amplitudes)+t.exponents[exponentGroups[frequency>>shift]], 0)
		tone := toneStart{part, channel, frequency, exponent, r.bits(3)}
		if part >= parts2 {
			tone.part -= parts2
		}
		other := tone
		if isStereo {
			other.channel ^= 1
			other.exponent -= r.code(d.codes.stereoLevels)
			if other.phase -= r.code(d.codes.phases); other.phase < 0 {
				other.phase += 8
			}
			other.phase &= 0xff
		}
		if frequency>>shift+1 >= d.toneLimit {
			continue
		}
		added := 1
		if isStereo {
			added = 2
		}
		if len(t.starts)+added > mostStarts {
			return
		}
		if t.firsts[duration] < 0 {
			t.firsts[duration] = len(t.starts)
		}
		t.starts = append(t.starts, tone, other)[:len(t.starts)+added]
	}
}

// synthesizeTones adds the samples of the tones to the output.
//
// Parameters:
//   - part: the index of the part.
func (d *decoder2) synthesizeTones(part int) {
	t := &d.tones
	for channel := range d.channels {
		clear(d.spectra[channel][:])
	}
	for end := t.end; t.start != end; t.start = (t.start + 1) % mostTones {
		d.playTone(&t.active[t.start])
	}
	for duration := range t.pending {
		list := t.pending[duration]
		for len(list) > 0 && list[0].part == part {
			d.startTone(duration, &list[0])
			list = list[1:]
		}
		t.pending[duration] = list
	}
	for channel := range d.channels {
		spectrum := tx.ToComplex(d.spectra[channel][:])
		spectrum[0].Re *= 2
		spectrum[0].Im = 0
		spectrum[d.spectrumSize] = tx.Complex[float32]{}
		times := d.times[:2*d.spectrumSize]
		d.transform.Real(times, d.spectra[channel][:], 1)
		output := d.output[channel][:len(times)]
		for i, v := range times {
			output[i] += v
		}
	}
}

// startTone plays the first part of a tone.
//
// Parameters:
//   - duration: the duration.
//   - s: the tone.
func (d *decoder2) startTone(duration int, s *toneStart) {
	shift := durations - duration
	frequency := s.frequency >> shift
	if frequency >= d.toneLimit {
		return
	}
	table := &toneLevels[1]
	if d.isType23 {
		table = &toneLevels[0]
	}
	tone := tone2{
		channel: s.channel, frequency: frequency, shape: &toneShapes[duration][s.frequency-frequency<<shift],
		phase: 64*s.phase - frequency<<8 - quarter, phaseStep: (2*s.frequency + 1) << (7 - shift), duration: duration,
		edge: min(frequency, 2),
	}
	if frequency >= 60 {
		tone.edge = 3
	}
	if s.exponent >= 0 {
		tone.level = table[s.exponent&63]
	}
	d.playTone(&tone)
}

// playTone adds a tone to the spectrum of the present part. If the tone continues, the function adds it to the ring.
//
// Parameters:
//   - tone: the tone.
func (d *decoder2) playTone(tone *tone2) {
	const angle = 2 * math.Pi / circle
	tone.phase += tone.phaseStep
	level := float64(envelopes[tone.duration][tone.time] * tone.level)
	phase := float64(tone.phase) * angle
	c := tx.Complex[float32]{Re: float32(level * libm.Cos(phase)), Im: float32(level * libm.Sin(phase))}
	spectrum := tx.ToComplex(d.spectra[tone.channel][:])
	if tone.duration >= sharpDuration || tone.edge >= 3 {
		addTone(spectrum[tone.frequency:], c)
	} else {
		s := tone.shape
		low := [2]float32{s[3] - s[0], -s[4]}
		high := [4]float32{float32(1 - float64(s[2]) - float64(s[3])), float32(float64(s[1]+s[4]) - 1), s[0] - s[1], s[2]}
		for i, f := range low {
			v := &spectrum[tone.frequency+edgeOffsets[tone.edge][i]]
			v.Re += float32(c.Re * f)
			if tone.edge <= i {
				f = -f
			}
			v.Im += float32(c.Im * f)
		}
		for i, f := range high {
			v := &spectrum[tone.frequency+i]
			v.Re += float32(c.Re * f)
			v.Im += float32(c.Im * f)
		}
	}
	if tone.time++; tone.time < 32>>tone.duration-1 {
		t := &d.tones
		t.active[t.end] = *tone
		t.end = (t.end + 1) % mostTones
	}
}
