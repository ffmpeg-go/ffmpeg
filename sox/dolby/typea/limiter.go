// The compressor of one band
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

package typea

import (
	"math"

	"github.com/avsuite-go/ffmpeg/sox/dolby/internal/compander"
)

// The voltages and the parts of the compressor. The names of the parts are those of band 1 in the drawing of the module "Cat. No.
// 22". Resistances are in kilohms, thus conductances are in millisiemens.
const (
	amplifier = 8.7 // The gain without attenuation: 2 mV at the input give 17 mV, because the transistors always conduct a little.
	diode     = .5  // The voltage of a silicon diode that conducts.

	r106, r107, r108 = 10., 3.3, 47. // The attenuator.
	r125, r126       = 4.3, 10.      // They mix the output with the input for the detector.
	r136, r137       = 20., 20.      // The first filter of the control voltage.
	r135, r140       = 560., 47.
	c110, c106       = .1e-3, 2.2e-3 // In farads divided by 1000, thus "resistance*capacitance" is in seconds.
)

// The properties of the transistors. The factory adjusts each module, thus the drawing does not have these values. With them, the
// test of a compressor in the manual gives the correct voltages at the output and at C106.
const (
	sense     = 12.2 // The gain before the rectifier.
	idle      = .279 // The voltage that the rectifier needs before it operates.
	slope     = .57  // The change of the conductance of a transistor, in millisiemens per volt.
	gate1     = .309 // The control voltage at which the first transistor starts to conduct,
	gate2     = .606 // and the second one.
	curvature = .04  // The range near these voltages in which the conductance changes gradually.
)

// limiter is the side path of one band. It keeps its output below a constant level, and a loud sound decreases the output more.
type limiter struct {
	compander.Linear         // The filter of the band.
	scale            float64 // The voltage in the module for 1 V at the input.
	gain             float64 // The gain between the attenuator and the output.
	limit            float64

	attenuation   float64
	first, second float64 // The voltages of C110 and C106.

	charge, discharge, transfer, quick, drain float64 // The parts of the changes of the voltages in one sample.
}

// newLimiter returns the side path of a band.
//
// Parameters:
//   - filter: the filter of the band.
//   - gain: the gain without attenuation.
//   - scale: the voltage in the module for 1 V at the input.
//   - speed: 1, or 2 for a band in which the control operates two times as fast.
//   - rate: the sample rate.
func newLimiter(filter compander.Linear, gain, scale, speed, rate float64) *limiter {
	part := func(resistance, capacitance float64) float64 { return min(speed/(resistance*capacitance*rate), 1) }
	const driver = 1. // The resistance of the transistor that charges C106 through D106 and D107.
	l := &limiter{
		Linear: filter, scale: scale, gain: gain, limit: diode / amplifier * gain / scale,
		charge: part(r137, c110), discharge: part(r135, c110), transfer: part(r140, c106), quick: part(driver, c106),
		drain: 3.7 * part(r140, c106), // The current that R138 can take from C106 is that of 3.7 V.
	}
	l.attenuate()
	return l
}

// Ahead implements [compander.Linear].
func (l *limiter) Ahead() (gain, rest float64) {
	gain, rest = l.Linear.Ahead()
	total := float64(l.gain * l.attenuation)
	return gain * total, rest * total
}

// Next implements [compander.Linear]. The output does not include the limit.
func (l *limiter) Next(in float64) float64 {
	band := l.Linear.Next(in)
	out := band * l.attenuation

	// At a high level, the input has more effect on the detector than the output. This decreases the output more.
	input := band * l.scale
	output := clip(amplifier*l.attenuation*input, diode)
	l.control(math.Abs(float64(output*r126)+float64(input*r125)) / (r125 + r126) * sense)
	l.attenuate()
	return out * l.gain
}

// Limit implements [compander.Side].
func (l *limiter) Limit() float64 { return l.limit }

// clip limits a value to the range from -limit to limit.
func clip(v, limit float64) float64 { return min(max(v, -limit), limit) }

// control changes the control voltage.
//
// Parameters:
//   - v: the voltage at the rectifier without its sign.
func (l *limiter) control(v float64) {
	v = v - idle - l.first
	base := l.first
	if v > 0 {
		// D104 and D105 bypass R136 for a large change.
		change := max(v*(r137/(r136+r137)), v-2*diode)
		base += change
		l.first += float64(change * l.charge)
	}
	l.first -= float64(l.first * l.discharge)

	// D106 and D107 bypass R140 for a large increase, and D108 for a large decrease.
	const up, down = .65, .55
	difference := base - l.second
	l.second += float64(difference * l.transfer)
	if difference > up {
		l.second += float64((difference - up) * l.quick)
	} else if difference < -down {
		l.second += max(float64((difference+down)*l.quick), -l.drain)
	}
}

// attenuate calculates the attenuation for the control voltage.
func (l *limiter) attenuate() {
	first := conductance(l.second - gate1)
	first /= 1 + float64(r107*first) // R107 is in series.
	second := conductance(l.second - gate2)
	divider := 1 + float64(r108*second)
	load := float64(divider*first) + second // The current in R106 for 1 V at the output.
	l.attenuation = 1 / (divider + float64(r106*load))
}

// conductance returns the conductance of a transistor.
//
// Parameters:
//   - v: the difference between the control voltage and the voltage at which the transistor starts to conduct.
func conductance(v float64) float64 {
	return float64(slope / 2 * (v + math.Sqrt(float64(v*v)+curvature*curvature)))
}
