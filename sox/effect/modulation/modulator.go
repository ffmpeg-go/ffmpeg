// libSoX internal DSP functions.
// Copyright (c) 2008 robs@users.sourceforge.net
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

// Ported to Go from src/effects_i.c in sox_ng 14.9.0.1.

// Package modulation has the effects that change the length of a delay all the time, and the effects that make a sound
// with an oscillator.
package modulation

import (
	"errors"
	"math"

	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/sox/effect"
)

// These are the methods to read a delay line between two samples.
const (
	nearest = iota
	linear
	quadratic
)

// These are the forms of an oscillator.
const (
	sine = iota
	triangle
)

// maxTable is the maximum number of steps in an oscillator.
const maxTable = 1 << 28

// modulator has the options that all effects in this package with a variable delay have in common.
type modulator struct {
	interpolation int
	wave          int
}

// options reads the options at the start of the arguments, and returns the other arguments. As in SoX, only the first
// letter of an option is important.
//
// Parameters:
//   - args: the arguments.
func (m *modulator) options(args []string) ([]string, error) {
	for ; len(args) > 0 && len(args[0]) > 1 && args[0][0] == '-'; args = args[1:] {
		switch c := args[0][1]; {
		case c == 'n':
			m.interpolation = nearest
		case c == 'l':
			m.interpolation = linear
		case c == 'q':
			m.interpolation = quadratic
		case c == 's':
			m.wave = sine
		case c == 't':
			m.wave = triangle
		case c == '.' || '0' <= c && c <= '9':
			return args, nil // This is a negative number.
		default:
			return nil, effect.ErrUsage
		}
	}
	return args, nil
}

// table makes the delays for one cycle of the oscillator.
//
// Parameters:
//   - size: the number of steps, which can have a fraction.
//   - low, high: the limits of the delay in samples.
//   - phase: the start of the oscillator in radians.
func (m *modulator) table(size, low, high, phase float64) ([]float32, error) {
	if size < 1 {
		return nil, errors.New("the speed must not be more than the sample rate")
	}
	if size > maxTable {
		return nil, errors.New("the speed is too low")
	}
	table := make([]float32, int(size))
	count := float64(len(table))
	start := int(float64(phase/math.Pi/2*count) + .5)
	for i := range table {
		point := (i + start) % len(table)
		var d float64
		if m.wave == sine {
			d = (libm.Sin(float64(point)/count*2*math.Pi) + 1) / 2
		} else {
			d = float64(point) * 2 / count
			switch 4 * point / len(table) {
			case 0:
				d += .5
			case 1, 2:
				d = 1.5 - d
			case 3:
				d -= 1.5
			}
		}
		d = float64(d*(high-low)) + low
		if m.interpolation == nearest {
			d = math.Floor(d + .5)
		}
		table[i] = float32(d)
	}
	return table, nil
}

// quadraticRead returns the value of a parabola through three samples.
//
// Parameters:
//   - d0, d1, d2: the samples.
//   - x: the distance from the first sample.
func quadraticRead(d0, d1, d2, x float64) float64 {
	d1, d2 = d1-d0, d2-d0
	a := float64(d2*.5) - d1
	b := float64(d1*2) - float64(d2*.5)
	return d0 + float64((float64(a*x)+b)*x)
}
