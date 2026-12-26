// A side path with a sliding filter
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

package compander

import "math"

// SlidingBand is a side path with a high-pass filter that slides. A loud sound moves the filter to a higher frequency, thus
// noise at high frequencies stays in the side path while the sound does not.
type SlidingBand struct {
	SlidingBandValues
	rate   float64
	shunt  float64
	limit  float64
	fixed  Section
	slide  Section
	weight Section
	Detector
}

// SlidingBandValues has the properties of a [SlidingBand]. The frequencies are in Hz.
type SlidingBandValues struct {
	Fixed float64 // The cutoff of the filter that does not slide.
	Shunt float64 // The frequency below which the sliding filter has a constant gain.
	Idle  float64 // The distance between the cutoff of the sliding filter and Shunt if there is no sound.
	Slope float64 // The change of this distance for a control voltage of 1 V.

	Weight float64 // The cutoff of the high-pass filter before the detector.
	Gain   float64
	Sense  float64 // The gain before the detector.
	Limit  float64 // The largest output in volts.
}

// NewSlidingBand returns a side path.
//
// Parameters:
//   - v: the properties.
//   - rate: the sample rate.
func NewSlidingBand(v SlidingBandValues, rate float64) *SlidingBand {
	b := &SlidingBand{
		SlidingBandValues: v, rate: rate, shunt: Warp(v.Shunt, rate), limit: v.Limit,
		fixed:  NewSection(0, Warp(v.Fixed, rate), v.Gain),
		weight: NewSection(0, Warp(v.Weight, rate), v.Sense),
	}
	b.Detector = NewDetector(rate)
	b.move()
	return b
}

// move sets the sliding filter for the control voltage.
func (b *SlidingBand) move() {
	b.slide.Set(b.shunt, Warp(b.Shunt+b.Idle+float64(b.Slope*b.Voltage()), b.rate), 1)
}

// Ahead implements [Linear].
func (b *SlidingBand) Ahead() (gain, rest float64) {
	return b.slide.b0 * b.fixed.b0, float64(b.slide.b0*b.fixed.state) + b.slide.state
}

// Next implements [Linear]. The output does not include the limit.
func (b *SlidingBand) Next(in float64) float64 {
	out := b.slide.Next(b.fixed.Next(in))
	b.Detector.Next(math.Abs(b.weight.Next(out)))
	b.move()
	return out
}

// Limit implements [Side].
func (b *SlidingBand) Limit() float64 { return b.limit }

// Detector makes a control voltage from the peaks of a signal. It has two capacitors, each with a diode. A loud sound charges them
// quickly. Without a sound, they need approximately 0.1 s to lose their charge, which prevents distortion at low frequencies.
type Detector struct {
	charge, discharge, transfer float64 // The parts of the difference in voltage that change in one sample.
	first, second               float64 // The voltages of the capacitors.
}

// diode is the voltage of a diode that conducts.
const diode = .55

// ChargeTime is the time constant for a sudden loud sound in the control circuit of Dolby B, in seconds.
const ChargeTime = 2.7e3 * .1e-6

// NewDetector returns a detector. The parts of the circuit have the same values as in the effect "dolbyb".
//
// Parameters:
//   - rate: the sample rate.
func NewDetector(rate float64) Detector {
	const (
		load   = 270e3
		first  = .1e-6
		second = .33e-6
	)
	part := func(resistance, capacitance float64) float64 { return min(1/(resistance*capacitance*rate), 1) }
	return Detector{charge: min(1/(ChargeTime*rate), 1), discharge: part(load, first), transfer: part(load, second)}
}

// Next processes a sample.
//
// Parameters:
//   - v: the voltage of the signal without its sign.
func (d *Detector) Next(v float64) {
	d.first += float64(max(0, v-d.first-diode)*d.charge) - float64(d.first*d.discharge)
	d.second += float64((d.first - d.second) * d.transfer)
	d.second = max(d.second, d.first-diode)
}

// Voltage returns the control voltage.
func (d *Detector) Voltage() float64 { return d.second }
