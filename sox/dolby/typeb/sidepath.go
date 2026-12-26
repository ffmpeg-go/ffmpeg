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

// Ported to Go from libdolbyb/Param.h, libdolbyb/HPF1.c, libdolbyb/HPF2SetVals.c, libdolbyb/DCfilter.c and libdolbyb/SidePath.c in sox_ng 14.9.0.1.

package typeb

import "math"

// volt is the number of units in one volt. The samples and all other voltages are integers.
const volt = 1000000000

// sampleUnit is the value of one step of a sample with 16 bits.
const sampleUnit = 61035

// factorTarget is approximately the size of the integers that contain the factors of the filters.
const factorTarget = 1000000

// The parts of the circuit in ohms and farads.
const (
	fixedResistor   = 3300 // For the fixed high-pass filter.
	fixedCapacitor  = 326e-10
	slidingResistor = 47000 // For the sliding filter. The transistor is the other resistor.
	slideCapacitor  = 47e-10
	offsetResistor  = 10000 // For the filter that removes a constant voltage.
	offsetCapacitor = 1e-4
)

// The properties of the field-effect transistor, which operates as a variable resistor.
const (
	saturationCurrent = 6.0 // In mA.
	cutoffVoltage     = -4.0
)

// slidingSteps is the number of steps in the tables for the voltage at the transistor.
const slidingSteps = 1000

// attenuationUnit is the value of no attenuation in the table of the sliding filter.
const attenuationUnit = 1000000

// ratio is a factor with integers.
type ratio struct{ numerator, denominator int64 }

// newRatio returns a factor with a numerator that is almost equal to a target.
//
// Parameters:
//   - value: the factor.
//   - target: the numerator.
func newRatio(value, target float64) ratio {
	denominator := math.Round(target / value)
	return ratio{int64(math.Round(value * denominator)), int64(denominator)}
}

// apply multiplies a voltage by the factor.
//
// Parameters:
//   - v: the voltage.
func (r ratio) apply(v int64) int64 { return v * r.numerator / r.denominator }

// cutoff returns the frequency of a filter.
//
// Parameters:
//   - rc: the product of the resistance and the capacitance.
func cutoff(rc float64) float64 { return 1 / (2 * math.Pi * rc) }

// circuit has the parts of the circuit that do not change with the sound. All channels use it together.
type circuit struct {
	form        int // The order of the filters, from 1 to 4.
	repetitions int // The number of times that the sliding filter processes each sample.
	fixed       ratio
	offset      ratio
	gate        *gateTables

	// The tables for the sliding filter. The position is the voltage at the transistor.
	resolution  int64 // The voltage between two positions.
	maximum     int64 // The maximum voltage.
	attenuation []int64
	divider     []int64 // For the resistor and the transistor as a voltage divider.
	slide       []int64
	dividerUnit int64
	slideUnit   int64
}

// newCircuit makes the tables.
//
// Parameters:
//   - form: the order of the filters, from 1 to 4.
//   - rate: the sample rate of the sound.
//   - factor: the sliding filter uses the sample rate multiplied by this number.
//   - all: use the higher rate also for the other filters.
func newCircuit(form, rate, factor int, all bool) *circuit {
	c := &circuit{form: form, repetitions: factor}
	high := float64(rate * factor)
	low := float64(rate)
	if all {
		low, c.repetitions = high, 1
	}

	rc := fixedResistor * fixedCapacitor
	rc = float64(rc * highPass.at(cutoff(rc)/low))
	period := float64(1 / low)
	c.fixed = newRatio(rc/(rc+period), factorTarget)

	rc = offsetResistor * offsetCapacitor
	rc = float64(rc * lowPass.at(cutoff(rc)/low))
	a := period / (rc + period)
	denominator := math.Round(1 / a)
	for float64(a*denominator) > 1 {
		denominator--
	}
	for float64(a*denominator) < 1 {
		denominator++
	}
	c.offset = ratio{int64(math.Round(a * denominator)), int64(denominator)}

	c.gate = newGateTables(low)
	c.makeSliding(high)
	return c
}

// resistance returns the resistance of the transistor at a position in the tables.
//
// Parameters:
//   - at: the position.
func (c *circuit) resistance(at int) float64 {
	gate := max(-float64(int64(at)*c.resolution)/volt, cutoffVoltage+.0001)
	r := 2000 / saturationCurrent * (1 / (1 - float64(gate/cutoffVoltage)))
	return min(max(r, 100), 1000000)
}

// makeSliding makes the tables for the sliding filter.
//
// Parameters:
//   - rate: the sample rate of the filter.
func (c *circuit) makeSliding(rate float64) {
	c.maximum = int64(math.Round(volt * -cutoffVoltage))
	c.resolution = c.maximum / slidingSteps
	divide := func(at int) float64 {
		r := c.resistance(at)
		return r / (r + slidingResistor)
	}
	c.dividerUnit = newRatio(divide(0), factorTarget).denominator

	// If the frequency becomes too high for the sample rate, the level decreases instead.
	const highest = .2
	want := c.resistance(0) * slideCapacitor
	minimum := max(1/(2*math.Pi*(rate*highest)), want)
	maximum := fixedResistor * fixedCapacitor
	filter := func(at int) (factor, level float64) {
		rc := c.resistance(at) * slideCapacitor
		if c.form%2 == 0 {
			rc = min(rc, maximum)
		}
		level = 1
		if minimum > want && rc < minimum {
			level = 1 - (minimum-rc)/(minimum-want)
			rc = minimum
		}
		rc = float64(rc * highPass.at(cutoff(rc)/rate))
		return rc / (rc + float64(1/rate)), level
	}
	last, _ := filter(slidingSteps)
	c.slideUnit = newRatio(last, factorTarget).denominator

	previous := int64(0)
	for at := range slidingSteps + 1 {
		factor, level := filter(at)
		previous = max(previous, int64(math.Round(float64(c.slideUnit)*factor)))
		c.slide = append(c.slide, previous)
		c.attenuation = append(c.attenuation, int64(math.Round(attenuationUnit*level)))
		c.divider = append(c.divider, int64(math.Round(float64(c.dividerUnit)*divide(at))))
	}
}

// levels has the values that the calibration finds.
type levels struct {
	gain   float64 // The gain of the side path.
	source int64   // The voltage at the source of the transistor.
}

// path is the side path of the circuit for one channel. It makes the signal that an encoder adds to the sound and a decoder
// removes from it.
//
// The path is a sliding high-pass filter. A loud signal moves its frequency up, thus only quiet high frequencies pass.
type path struct {
	*circuit
	gain    ratio // Before the filters.
	sense   ratio // Before the control of the gate.
	source  int64
	resting int64 // The voltage at the gate if there is no sound.
	limit   int64 // The two diodes at the output limit the voltage to this value.
	clamped bool  // Do not control the gate. Only the calibration uses this.
	gate    gate

	fixedFilter   filter
	slidingFilter filter
	divide        int64 // The values from the tables for the current voltage at the gate.
	factor        int64
	level         int64

	trial struct {
		fixedIn, fixedOut int64 // The values of the two filters.
		slideIn, slideOut int64
		slide             int64 // The output of the sliding filter.
		total             int64 // The output before the diodes.
	}
}

// filter has the last values of a high-pass filter. The offset filter removes a constant voltage from the output, which could
// come from the rounding.
type filter struct {
	in, out   int64
	mean      int64
	remainder int64
}

// accept keeps the values of a sample.
//
// Parameters:
//   - in, out: the values for the next sample.
//   - signal: the signal for the offset filter.
//   - offset: the factor of the offset filter.
func (f *filter) accept(in, out, signal int64, offset ratio) {
	sum := (signal-f.mean)*offset.numerator + f.remainder
	f.remainder = sum % offset.denominator
	f.mean += sum / offset.denominator
	f.in, f.out = in, out-f.mean
}

// newPath returns a side path.
//
// Parameters:
//   - c: the circuit.
//   - l: the levels from the calibration.
//   - threshold: the factor for the level at which the filter starts to slide.
func newPath(c *circuit, l levels, threshold float64) *path {
	p := &path{
		circuit: c, gain: newRatio(l.gain, 1<<20), sense: newRatio(10*threshold, 1<<20), source: l.source, resting: 7.5 * volt,
		limit: int64(math.Round(.6 / threshold * volt)),
	}
	p.setGate(0)
	return p
}

// setGate moves the sliding filter.
//
// Parameters:
//   - v: the output of the control.
func (p *path) setGate(v int64) {
	v = min(max(p.source-p.resting-v, 0), p.maximum)
	at := v / p.resolution
	next := min(at+1, slidingSteps)
	rest := v - at*p.resolution
	between := func(table []int64) int64 { return table[at] + rest*(table[next]-table[at])/p.resolution }
	p.divide, p.factor, p.level = between(p.divider), between(p.slide), between(p.attenuation)
}

// try returns the output for a sample. It does not change the filters until the call of accept.
//
// Parameters:
//   - in: the sample.
func (p *path) try(in int64) int64 {
	t := &p.trial
	in = p.gain.apply(in)
	if p.form%2 == 1 {
		in = p.tryFixed(in)
	}
	divided := int64(0)
	if p.form <= 2 {
		divided = in * p.divide / p.dividerUnit
	}
	sample := in - divided
	last, out, sum := p.slidingFilter.in, p.slidingFilter.out, int64(0)
	for range p.repetitions {
		out = (out + sample - last) * p.factor / p.slideUnit
		last = sample
		sum += out
	}
	t.slideIn, t.slideOut = last, out
	t.slide = sum / int64(p.repetitions) * p.level / attenuationUnit
	if p.form > 2 {
		divided = (in - t.slide) * p.divide / p.dividerUnit
	}
	if p.form%2 == 0 {
		divided = p.tryFixed(divided)
	}
	t.total = t.slide + divided
	return min(max(t.total, -p.limit), p.limit)
}

// tryFixed returns the output of the fixed filter for a sample.
//
// Parameters:
//   - in: the sample.
func (p *path) tryFixed(in int64) int64 {
	p.trial.fixedIn = in
	p.trial.fixedOut = p.fixed.apply(p.fixedFilter.out + in - p.fixedFilter.in)
	return p.trial.fixedOut
}

// clipped tells if the diodes changed the last output.
func (p *path) clipped() bool { return p.trial.total > p.limit || p.trial.total < -p.limit }

// accept makes the last trial permanent.
//
// Parameters:
//   - signal: the signal for the offset filter of the sliding filter. The encoder and the decoder of the C version use
//     different signals.
func (p *path) accept(signal int64) {
	t := &p.trial
	p.fixedFilter.accept(t.fixedIn, t.fixedOut, t.fixedOut, p.offset)
	p.slidingFilter.accept(t.slideIn, t.slideOut, signal, p.offset)
	if p.clamped {
		p.setGate(0)
		return
	}
	p.setGate(p.gate.next(p.circuit.gate, p.sense.apply(t.total)))
}
