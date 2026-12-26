// Copyright (C) 2025 Martin Guy <martinwguy@gmail.com>
// based on dolbybcsoftwaredecode by Richard Evans 2018.
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License version 2
// as published by the Free Software Foundation.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from libdolbyb/Calibrate.c in sox_ng 14.9.0.1.

package typeb

import (
	"math"
	"sync"

	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// settings has all parameters that change the result of the calibration.
type settings struct {
	form   int // The order of the filters, from 1 to 4.
	rate   int
	factor int  // The factor for the sample rate of the sliding filter.
	all    bool // Use the higher rate for all filters.
}

// calibrations has the results for the settings that the program used.
var calibrations sync.Map

// levels returns the levels for the settings.
//
// Parameters:
//   - c: the circuit for these settings.
func (s settings) levels(c *circuit) levels {
	if l, ok := known[s]; ok {
		return l
	}
	l, ok := calibrations.Load(s)
	if !ok {
		l, _ = calibrations.LoadOrStore(s, calibrate(c, s.rate))
	}
	return l.(levels)
}

// calibration measures the level of a test tone after an encoder.
type calibration struct {
	circuit *circuit
	rate    int
	tone    []int64 // The tone repeats after these samples.
}

// calibrate finds the levels for a circuit. A tone of 5 kHz with 17.5 mV must become 10 dB louder if the filter does not
// slide, and 8 dB if it does.
//
// Parameters:
//   - c: the circuit.
//   - rate: the sample rate.
func calibrate(c *circuit, rate int) levels {
	const frequency = 5000
	t := &calibration{c, rate, make([]int64, rate/commonDivisor(rate, frequency))}
	angle, step, amplitude := 0., 2*math.Pi*frequency/float64(rate), 17.5*math.Sqrt2*volt/1000
	for i := range t.tone {
		t.tone[i] = int64(math.Round(float64(libm.Sin(angle) * amplitude)))
		angle += step
	}
	sum := int64(0)
	for i := range 5 * rate {
		v := t.tone[i%len(t.tone)]
		sum += max(v, -v)
	}
	reference := float64(sum / int64(5*rate))
	target := func(decibels float64) int64 { return int64(math.Round(float64(reference * math.Pow(10, decibels/20)))) }

	l := levels{source: 11.5 * volt} // This voltage and the clamped gate set the lowest frequency.
	l.gain = t.findGain(l, target(10))
	l.source = t.findSource(l, target(8))
	return l
}

// commonDivisor returns the largest common divisor of two numbers.
//
// Parameters:
//   - a, b: the numbers.
func commonDivisor(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

// measure returns the mean level of the tone after an encoder.
//
// Parameters:
//   - l: the levels to examine.
//   - warm: the number of seconds before the measurement starts.
//   - clamped: do not control the gate, and set its voltage to zero.
func (t *calibration) measure(l levels, warm int, clamped bool) int64 {
	e := encoder{newPath(t.circuit, l, 1)}
	if e.clamped = clamped; clamped {
		e.resting = 0
		e.setGate(0)
	}
	sum, at := int64(0), 0
	for i := range (warm + 5) * t.rate {
		v := e.next(t.tone[at])
		if at++; at == len(t.tone) {
			at = 0
		}
		if i >= warm*t.rate {
			sum += max(v, -v)
		}
	}
	return sum / int64(5*t.rate)
}

// findGain returns the gain of the side path that gives a mean level.
//
// Parameters:
//   - l: the other levels.
//   - target: the mean level.
func (t *calibration) findGain(l levels, target int64) float64 {
	try := func(gain float64) int64 {
		l.gain = gain
		return t.measure(l, 0, true)
	}
	low, high := 2.3, 4.5
	lowResult, highResult := try(low), try(high)
	last, gain, lastResult, result := low, high, lowResult, highResult
	for result != lastResult {
		last, lastResult = gain, result
		gain = low + (high-low)*float64(target-lowResult)/float64(highResult-lowResult)
		if result = try(gain); result > target {
			high, highResult = gain, result
		} else if result < target {
			low, lowResult = gain, result
		}
	}
	return (gain + last) / 2
}

// findSource returns the voltage at the source of the transistor that gives a mean level.
//
// Parameters: refer to findGain.
func (t *calibration) findSource(l levels, target int64) int64 {
	try := func(source int64) int64 {
		l.source = source
		return t.measure(l, 2, false)
	}
	low, high := int64(11.25*volt), int64(11.51*volt)
	lowResult, highResult := try(low), try(high)
	last, source, lastResult, result := low, high, lowResult, highResult
	for result != lastResult {
		last, lastResult = source, result
		source = low + (high-low)*(target-lowResult)/(highResult-lowResult)
		if source == last {
			continue
		}
		if result = try(source); result > target {
			high, highResult = source, result
		} else if result < target {
			low, lowResult = source, result
		}
	}
	return (source + last + 1) / 2
}
