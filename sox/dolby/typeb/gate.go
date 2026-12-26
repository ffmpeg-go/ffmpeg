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

// Ported to Go from libdolbyb/SetGate.c in sox_ng 14.9.0.1.

package typeb

import "math"

// The parts of the control circuit in ohms and farads. It has two low-pass filters, each with a diode.
const (
	seriesResistor  = 2700 // In series with the first diode.
	loadResistor    = 270000
	firstCapacitor  = 1e-7
	secondCapacitor = 3.3e-7
)

// The first and the last positions in the tables. The steps are 10 mV for the first filter and 1 mV for the second one.
const (
	firstStart, firstEnd   = 25, 1000
	secondStart, secondEnd = 1, 700
	firstStep              = volt / 100
	secondStep             = volt / 1000
)

// diodeCurrent returns the current through a diode in amperes.
//
// Parameters:
//   - v: the voltage in volts.
func diodeCurrent(v float64) float64 {
	const (
		e          = 2.718281828459
		saturation = 1e-12
		thermal    = 0.02585
	)
	return saturation * math.Pow(e, v/thermal-1)
}

// gateTables has the factors for the control circuit.
type gateTables struct {
	attenuation     []int64 // For the voltage at the input of the first filter.
	first, second   []int64
	attenuationUnit int64
	firstUnit       int64
	secondUnit      int64
	limit           int64 // The maximum input. A larger one could cause an overflow.
}

// newGateTables makes the tables.
//
// Parameters:
//   - rate: the sample rate.
func newGateTables(rate float64) *gateTables {
	const highestFactor = 1000000
	attenuate := func(resistance int) float64 { return float64(loadResistor) / float64(resistance+loadResistor) }
	filter := func(resistance, capacitance float64) float64 {
		rc := resistance * capacitance
		if capacitance == secondCapacitor && cutoff(rc) > 5000 {
			rc = 1 / (2 * math.Pi * 5000)
		}
		rc = float64(rc * lowPass.at(cutoff(rc)/rate))
		period := float64(1 / rate)
		return period / (rc + period)
	}
	first := func(resistance int) float64 {
		return filter(1/(1/float64(resistance)+1./loadResistor), firstCapacitor)
	}
	second := func(at int) float64 {
		v := float64(at) / 1000
		return filter(1/(1/(v/diodeCurrent(v))+1./loadResistor), secondCapacitor)
	}

	t := &gateTables{}
	resistances := seriesResistances()
	t.attenuationUnit = newRatio(attenuate(1000000), 1000000).denominator
	t.firstUnit = min(newRatio(first(1000000), factorTarget).denominator,
		int64(math.Round(highestFactor/first(resistances[len(resistances)-1]))))
	t.secondUnit = min(newRatio(second(secondStart), factorTarget).denominator, int64(math.Round(highestFactor/second(secondEnd))))
	for _, r := range resistances {
		t.attenuation = append(t.attenuation, int64(math.Round(float64(t.attenuationUnit)*attenuate(r))))
		t.first = append(t.first, int64(math.Round(float64(t.firstUnit)*first(r))))
	}
	for at := secondStart; at <= secondEnd; at++ {
		t.second = append(t.second, int64(math.Round(float64(t.secondUnit)*second(at))))
	}
	t.limit = int64(9e18/float64(max(t.attenuationUnit, t.firstUnit, t.secondUnit))) / 4
	return t
}

// seriesResistances returns the resistance of the first diode and its resistor for each position in the tables.
func seriesResistances() []int {
	list := make([]int, 0, firstEnd-firstStart+1)
	resistance := seriesResistor + 1000000 // More voltage gives less resistance, so the search continues from the last result.
	for at := firstStart; at <= firstEnd; at++ {
		v := float64(at) / 100
		tooHigh := func(resistance int) bool {
			current := v / float64(resistance)
			diode := v - float64(current*seriesResistor)
			switch {
			case diode <= 0:
				return false
			case diode > .7:
				return true
			}
			return diodeCurrent(diode) > current
		}
		high := resistance
		low := high - 1000
		for tooHigh(low) {
			high, low = low, low-1000
		}
		for low+1 < high {
			if middle := low + (high-low)/2; tooHigh(middle) {
				high = middle
			} else {
				low = middle
			}
		}
		for next := low + 1; next <= high && !tooHigh(next); next++ {
			low = next
		}
		resistance = low
		list = append(list, resistance)
	}
	return list
}

// gate has the voltages of the control circuit for one channel.
type gate struct{ first, second int64 }

// next processes one sample and returns the voltage for the gate of the transistor.
//
// Parameters:
//   - t: the factors.
//   - v: the sample.
func (g *gate) next(t *gateTables, v int64) int64 {
	v = min(max(v, -t.limit), t.limit)
	at := min(max((v-g.first)/firstStep, firstStart), firstEnd) - firstStart
	v = v * t.attenuation[at] / t.attenuationUnit
	g.first += (v - g.first) * t.first[at] / t.firstUnit

	difference := g.first - g.second
	at = min(max(difference/secondStep, secondStart), secondEnd) - secondStart
	// The diode keeps the voltage of the second filter within 0.6 V.
	g.second = max(g.second+difference*t.second[at]/t.secondUnit, g.first-volt*6/10)
	return g.second
}
