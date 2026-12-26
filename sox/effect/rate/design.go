// Effect: change sample rate  Copyright (c) 2008,12 robs@users.sourceforge.net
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

// Ported to Go from src/rate.c and src/rate_filters.h in sox_ng 14.9.0.1.

package rate

import (
	"errors"
	"math"

	"github.com/avsuite-go/ffmpeg/sox/internal/dsp"
)

// These values tell how much the filter can change the frequencies near the end of the pass band.
const (
	rolloffNone   = iota
	rolloffSmall  // 0.01 dB or less.
	rolloffMedium // 0.35 dB or less.
)

// lowBandwidth is the pass band for the quality "low", as a percentage.
const lowBandwidth = 67 + 5/8.

// settings are the properties that the user selects.
type settings struct {
	bits         float64 // The accuracy, or 0 for the cubic stage.
	phase        float64 // Refer to dsp.ChangePhase.
	bandwidth    float64 // The part of the frequencies that do not change, as a percentage.
	antiAliasing float64 // The part of the frequencies without aliasing, as a percentage.
	rolloff      int
	keepWidth    bool // Correct the pass band if two filters have an effect on it.
	precise      bool // Use a more accurate clock.
	interpolator int  // The type of the interpolation, or -1 to select it.
	maxSize      int  // The number of kilobytes for the coefficients.
	noSpecial    bool // Do not use special filters for a ratio of two small integers.
}

// interpolator is the number of phases of a filter as a power of 2, and the order of the interpolation between them.
type interpolator struct {
	phases float32
	order  int
}

// filterType describes a filter for the stage in the middle.
type filterType struct {
	taps          int // Zero to calculate it.
	beta          float32
	interpolators []interpolator
}

// filterTypes has the filters for each quality. The groups are for these conditions: the rate decreases and there is no
// stage before, the rate decreases and there is one, and the rate increases.
var filterTypes = [...]filterType{
	{0, -1, []interpolator{{7.2, 1}, {5.0, 2}}},
	{0, -1, []interpolator{{9.4, 1}, {6.7, 2}}},
	{0, -1, []interpolator{{12.4, 1}, {7.8, 2}}},
	{0, -1, []interpolator{{13.6, 1}, {9.3, 2}}},
	{0, -1, []interpolator{{10.5, 2}, {8.4, 3}}},
	{0, -1, []interpolator{{11.85, 2}, {9.0, 3}}},

	{0, -1, []interpolator{{8.0, 1}, {5.3, 2}}},
	{0, -1, []interpolator{{8.6, 1}, {5.7, 2}}},
	{0, -1, []interpolator{{10.6, 1}, {6.75, 2}}},
	{0, -1, []interpolator{{12.6, 1}, {8.6, 2}}},
	{0, -1, []interpolator{{9.6, 2}, {7.6, 3}}},
	{0, -1, []interpolator{{11.4, 2}, {8.65, 3}}},

	{fastTaps, 10.62, nil},
	{11, 11.28, []interpolator{{8, 1}, {6, 2}}},
	{0, -1, []interpolator{{9, 1}, {6, 2}}},
	{0, -1, []interpolator{{11, 1}, {7, 2}}},
	{0, -1, []interpolator{{13, 1}, {8, 2}}},
	{0, -1, []interpolator{{10, 2}, {8, 3}}},
	{0, -1, []interpolator{{12, 2}, {9, 3}}},
}

// fastTaps is the length of the filter for a low quality if the ratio has a small denominator.
const fastTaps = 42

// design is the division of a ratio into stages. The first stages divide the rate by two. Then there can be a stage with a
// filter for a small ratio, one for the remaining part of the ratio, and a second one for a small ratio.
type design struct {
	settings
	factor float64 // The input rate divided by the output rate.
	mode   int     // The quality of the filter in the middle.

	halves            int
	preUp, preDown    int
	up                int
	down              float64
	postUp, postDown  int
	upsample          bool
	rational          bool
	attenuation       float64
	middleAttenuation float64
	transition        float64 // The width of the transition as a part of the bandwidth.
	stages            []func() stage
}

// decibels changes a factor to a level.
//
// Parameters:
//   - factor: the factor.
func decibels(factor float64) float64 { return float64(math.Log10(factor) * 20) }

// passEnd returns the part of the transition above the frequency where the level is -3 dB.
//
// Parameters:
//   - attenuation: the attenuation of the filter in dB.
func passEnd(attenuation float64) float64 {
	return float64((float64(1.6e-6*attenuation)-7.5e-4)*attenuation) + .646
}

// number changes a condition to 1 or 0.
//
// Parameters:
//   - condition: the condition.
func number(condition bool) int {
	if condition {
		return 1
	}
	return 0
}

// newStages returns functions that make the stages for a channel. The channels share the coefficients.
//
// Parameters:
//   - in, out: the sample rates.
//   - s: the properties.
func newStages(in, out float64, s settings) ([]func() stage, error) {
	d := &design{settings: s, factor: in / out, preUp: 1, preDown: 1, up: 1, down: in / out, postUp: 1, postDown: 1}
	if s.rolloff > rolloffSmall {
		d.mode = number(d.factor > 1 || s.bandwidth > lowBandwidth)
	} else {
		d.mode = int(math.Ceil(2 + float64((s.bits-17)/4)))
	}
	if s.bits != 0 {
		d.divide()
	}
	hasPre, hasMiddle, hasPost := d.preUp*d.preDown != 1, float64(float64(d.up)*d.down) != 1, d.postUp*d.postDown != 1

	// Each stage adds errors, thus the filters must be better if there are more stages.
	d.attenuation = (s.bits + 1) * decibels(2)
	d.middleAttenuation = d.attenuation
	filters := d.halves + number(hasPre) + number(hasPost)
	if hasMiddle && filters > 0 {
		d.attenuation += decibels(2)
		d.middleAttenuation = d.attenuation
	}
	if filters > 0 {
		d.attenuation += decibels(float64(filters))
	}
	for range d.halves {
		d.stages = append(d.stages, newHalf(d.attenuation))
	}
	d.transition = 1 - s.bandwidth/100
	tighten := 1.
	if hasPre {
		if s.keepWidth && hasPost {
			tighten = d.tighten()
		}
		highest := float64(max(d.preUp, d.preDown))
		if d.preDown == 0 {
			highest = d.down / float64(d.up)
		}
		if err := d.addSmall(1-float64(d.transition*tighten), highest, d.preUp, max(d.preDown, 1)); err != nil {
			return nil, err
		}
	}
	if s.bits == 0 {
		d.stages = append(d.stages, newCubic(d.down))
	} else if hasMiddle {
		if err := d.addMiddle(); err != nil {
			return nil, err
		}
	}
	if hasPost {
		ratio := 1.
		if d.upsample {
			ratio = d.factor * float64(d.postUp) / float64(d.postDown)
		}
		pass := 1 - float64((1-float64((1-d.transition)*ratio))*tighten)
		if err := d.addSmall(pass, float64(max(d.postUp, d.postDown)), d.postUp, d.postDown); err != nil {
			return nil, err
		}
	}
	return d.stages, nil
}

// divide selects the ratios of the stages.
func (d *design) divide() {
	special := number(!d.noSpecial)
	for again := true; again; {
		again = false
		maxUp := 1
		if d.interpolator <= 0 {
			maxUp = 2048
			if d.mode == 0 {
				maxUp = int(math.Ceil(float64(d.maxSize) * 1000 / (fastTaps * 8)))
			}
		}
		d.upsample = d.down < 1
		d.halves = 0
		for i := int(d.down*.5) >> 1; i > 0; i >>= 1 {
			d.down *= .5
			d.halves++
		}
		d.preDown = number(d.upsample || d.down > 1.5 && d.down < 2)
		d.postDown = 1 + number(d.down > 1 && d.preDown != 0)
		d.down /= float64(d.postDown)
		d.preUp = 1 + number(d.preDown == 0 && d.down < 2) + number(d.upsample && d.mode != 0)
		d.down *= float64(d.preUp)
		d.findRational(maxUp)

		up, down := d.preUp*d.up, int(d.down*float64(d.postDown))
		if (up|down)&1 == 0 {
			up, down = up/2, down/2
		}
		ratio := float64(d.preUp*d.up) / d.down
		if special == 1 && d.postUp == 1 && ratio > 4 && ratio != 5 {
			// Use a large ratio at the end, where one filter operates on its spectrum.
			d.postUp = 4
			for i := int(ratio/16) >> 1; i > 0; i >>= 1 {
				d.postUp *= 2
			}
			d.down = d.down * float64(d.postUp) / float64(d.up) / float64(d.preUp)
			d.up = 1
			again = true
		} else if d.rational && (max(up, down) < 3+2*special || up*down < 6*special) {
			d.preUp, d.preDown = up, down
			d.down, d.up, d.postDown = 1, 1, 1
		}
		if d.mode == 0 && (!d.rational || again) {
			d.mode++
			again = true
		}
	}
}

// findRational finds two integers for the ratio of the middle stage. If there are none, rational becomes false.
//
// Parameters:
//   - maxUp: the maximum of the first integer.
func (d *design) findRational(maxUp int) {
	fraction := d.down - math.Trunc(d.down)
	if d.rational = fraction == 0; d.rational {
		return
	}
	// This is the error of the clock with 32 bits.
	scaled := float64(fraction * (1 << 32))
	epsilon := math.Abs(float64(uint32(uint64(scaled+.5)))/scaled - 1)
	for i := 1; i <= maxUp; i++ {
		exact := float64(fraction * float64(i))
		nearest := int(exact + .5)
		if math.Abs(float64(nearest)/exact-1) > epsilon {
			continue
		}
		d.rational = true
		if nearest == i {
			if d.down = math.Ceil(d.down); d.down > 2 {
				d.halves++
				d.down /= 2
			}
		} else {
			d.down = float64(i*int(d.down) + nearest)
			d.up = i
		}
		return
	}
}

// tighten returns the factor for the transitions of the first and the last filter, so that the frequency with a level of
// -3 dB does not change.
func (d *design) tighten() float64 {
	a := d.attenuation
	x := float64((float64((2.1429e-4-float64(5.2083e-7*a))*a)-.015863)*a) + 3.95
	x = a * math.Pow((d.transition-float64(d.transition*passEnd(a)))/
		(float64(d.postDown)/(d.factor*float64(d.postUp))-1+d.transition), x)
	if x <= .035 {
		return 1
	}
	return float64((float64((4.3074e-3-float64(3.9121e-4*x))*x)-.040009)*x) + 1.0014
}

// addSmall adds a stage for a small ratio, which operates on the spectrum.
//
// Parameters:
//   - pass: the end of the pass band.
//   - nyquist: the frequency that is half of the higher sample rate, in the same unit.
//   - up, down: the ratio.
func (d *design) addSmall(pass, nyquist float64, up, down int) error {
	stop := 2 - d.antiAliasing/100
	modulo := 4
	if d.phase == 50 && up > 1 && up&(up-1) == 0 && nyquist == float64(up) {
		modulo = 2 * up
	}
	h := dsp.Transition{PassEnd: pass, StopStart: stop, Nyquist: nyquist, Attenuation: d.attenuation, Beta: -1, Modulo: modulo}.
		Design(0).Coefficients()
	postPeak := len(h) / 2
	if d.phase != 50 {
		h, postPeak = dsp.ChangePhase(h, d.phase)
	}
	filter := dsp.NewResampling(h, postPeak, up, down, stop == 1)
	if up > filter.Size() {
		return errors.New("the ratio of the rates is too large")
	}
	d.stages = append(d.stages, func() stage { return filter.NewConvolver() })
	return nil
}

// addMiddle adds the stage for the remaining part of the ratio.
func (d *design) addMiddle() error {
	hasPre := d.preDown != 0
	f := &filterTypes[6*(number(d.upsample)+number(hasPre))+d.mode-number(!d.upsample)]
	scale, nyquist, x := 1., 1., .5
	if !d.upsample {
		scale = float64(d.up) / d.down
		if hasPre {
			x = d.down / float64(d.up)
			nyquist = x
		}
	}
	pass := 1.
	if !hasPre {
		pass = scale
	} else if d.mode != 0 {
		pass = .5
	}
	stop := 2 - pass // The option for the aliasing would have only a small effect here.
	pass *= 1 - d.transition
	switch {
	case d.rolloff > rolloffSmall && d.mode != 0 && !hasPre:
		pass = float64(scale*.5) - .125
	case d.rolloff > rolloffSmall && d.mode != 0:
		pass = float64(scale*.05) + .1
	case d.rolloff == rolloffSmall:
		pass = stop - float64((stop-float64(.148*x)-float64(pass*.852))*(float64(.00813*d.bits)+.973))
	}
	filter := dsp.Transition{PassEnd: pass, StopStart: stop, Nyquist: nyquist, Attenuation: d.middleAttenuation, Beta: float64(f.beta)}

	// Select the interpolation between the phases. Zero is no interpolation.
	kind := number(!d.rational)
	if d.interpolator >= 0 {
		kind = max(d.interpolator, kind)
	}
	taps := f.taps
	for ; ; kind++ {
		order, phases := 0, d.up
		if kind > len(f.interpolators) {
			return errors.New("the option -i is not possible with these rates and this quality")
		}
		if kind > 0 {
			d.down /= float64(d.up)
			d.up = 1
			i := f.interpolators[kind-1]
			order = i.order
			phases = 1 << int(math.Ceil(float64(i.phases)+math.Log(scale)/math.Log(2)))
		}
		if f.taps == 0 {
			filter.Phases = max(phases, 19)
			taps = filter.Design(0).Taps/filter.Phases + 1
			if !hasPre {
				taps += taps & 1
			}
		}
		if taps&1 == 1 && kind == 0 && d.up&1 == 1 {
			phases *= 2
			d.up *= 2
			d.down *= 2
		}
		if size := taps * phases * (order + 1) * 8; d.interpolator < 0 && kind < 2 && kind < len(f.interpolators) && size/1000 > d.maxSize {
			continue
		}
		filter.Phases = phases
		d.stages = append(d.stages, d.newMiddle(newPolyphase(filter.Design(taps*phases-1).Coefficients(), taps, phases, order)))
		return nil
	}
}

// newMiddle returns the function that makes the stage for the remaining part of the ratio.
//
// Parameters:
//   - p: the coefficients.
func (d *design) newMiddle(p *polyphase) func() stage {
	start := float64(d.up) * .5 * float64(p.taps&1)
	switch {
	case p.order == 0:
		return func() stage { return &rational{p.window(), p, int(start), int(d.down + .5)} }
	case d.precise && d.mode > 1:
		return func() stage {
			return &precise{p.window(), p, newPreciseClock(start), newPreciseClock(d.down)}
		}
	}
	return func() stage { return &interpolated{p.window(), p, newClock(start), newClock(d.down)} }
}
