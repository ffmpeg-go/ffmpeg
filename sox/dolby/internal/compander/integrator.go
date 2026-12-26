// The control of a side path with slow integrators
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

// Integrator is the last part of the control of a side path. Its value changes slowly, thus a constant sound has a constant control
// value. A sudden loud sound goes to it directly ("overshoot suppression").
type Integrator struct {
	Sudden float64 // The last value of the overshoot suppression.

	value, limit, recovery float64
	slow, quick            float64 // The parts of the difference that change in one sample.
}

// NewIntegrator returns an integrator.
//
// Parameters:
//   - time: the time constant in seconds. The time constant for a sudden change is [ChargeTime].
//   - limit: the largest value.
//   - recovery: the difference from the slow input at which a diode decreases the value quickly.
//   - rate: the sample rate.
func NewIntegrator(time, limit, recovery, rate float64) Integrator {
	return Integrator{limit: limit, recovery: recovery, slow: Step(time, rate), quick: Step(ChargeTime, rate)}
}

// Step returns the part of the difference between the input and the value of an integrator that changes in one sample.
//
// Parameters:
//   - time: the time constant in seconds.
//   - rate: the sample rate.
func Step(time, rate float64) float64 { return min(1/(time*rate), 1) }

// Follow processes a sample.
//
// Parameters:
//   - slow: the input for a constant sound.
//   - sudden: the input for the overshoot suppression. It has an effect only while it is larger than the value.
func (i *Integrator) Follow(slow, sudden float64) {
	i.value += float64((slow - i.value) * i.slow)
	i.Sudden = sudden
	if sudden > i.value {
		i.value += float64((sudden - i.value) * i.quick)
	} else if v := slow + i.recovery; v < i.value {
		i.value += float64((v - i.value) * i.quick)
	}
	i.value = min(i.value, i.limit)
}

// Value returns the control value.
func (i *Integrator) Value() float64 { return i.value }
