// The filter adynamicequalizer, an equalizer that depends on the volume.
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

// Ported to Go from libavfilter/af_adynamicequalizer.c and libavfilter/adynamicequalizer_template.c in FFmpeg 9.1.

package sound

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	registerEffects(effectKind{
		name: "adynamicequalizer", description: "Apply Dynamic Equalization of input audio.",
		options: []string{
			"threshold", "dfrequency", "dqfactor", "tfrequency", "tqfactor", "attack", "release", "ratio", "makeup", "range", "mode",
			"dftype", "tftype", "auto", "precision",
		},
		timeline: avfilter.InternalTimeline, selectFormats: precisionFormats,
		make: func(o *avutil.Options) (processor, error) {
			e := &dynamicEqualizer{
				threshold:  o.Float("threshold", 0, 0, 100),
				frequency:  o.Float("dfrequency", 1000, 2, 1000000),
				quality:    o.Float("dqfactor", 1, 0.001, 1000),
				target:     o.Float("tfrequency", 1000, 2, 1000000),
				targetQ:    o.Float("tqfactor", 1, 0.001, 1000),
				attack:     o.Float("attack", 20, 0.01, 2000),
				release:    o.Float("release", 200, 0.01, 2000),
				ratio:      o.Float("ratio", 1, 0, 30),
				makeup:     o.Float("makeup", 0, 0, 1000),
				most:       o.Float("range", 50, 1, 2000),
				mode:       o.NamedInt("mode", 0, -1, 3, map[string]int{"listen": -1, "cutbelow": 0, "cutabove": 1, "boostbelow": 2, "boostabove": 3}),
				kind:       o.NamedInt("dftype", 0, 0, 3, map[string]int{"bandpass": 0, "lowpass": 1, "highpass": 2, "peak": 3}),
				targetKind: o.NamedInt("tftype", 0, 0, 2, map[string]int{"bell": 0, "lowshelf": 1, "highshelf": 2}),
				detection:  thresholdSource(o.NamedInt("auto", int(detectOff), 1, 4, map[string]int{"disabled": 1, "off": 2, "on": 3, "adaptive": 4})),
			}
			return &realProcessor{single: runDynamicEqualizer[float32](e), double: runDynamicEqualizer[float64](e)}, nil
		},
	})
}

// thresholdSource tells how a filter finds its threshold.
type thresholdSource int

const (
	_              thresholdSource = iota
	detectDisabled                 // Use the option.
	detectOff                      // Use the last threshold that the filter found, or the option.
	detectOn                       // The threshold is 0 dB.
	detectAdaptive                 // Find the loudest sound of the last second.
)

// dynamicEqualizer has the options of the filter. One filter measures the volume near a frequency, and a different filter changes
// the volume near a frequency.
type dynamicEqualizer struct {
	threshold, frequency, quality, target, targetQ, attack, release, ratio, makeup, most float64
	mode, kind, targetKind                                                               int
	detection                                                                            thresholdSource
}

// equalizerChannel is the state of a channel.
type equalizerChannel[F real] struct {
	analysis, detected, filtered [4]F // The states of the filters.
	threshold, level, gain       F
	a, m                         [3]F // The coefficients for the current gain.
	recent                       recentLevels[F]
	ready                        bool
}

// recentLevels has the volume of each sample in the last second.
type recentLevels[F real] struct {
	window        loudWindow
	logarithms    []F // The logarithms of the samples in the window.
	sum, sumOfLog F
	peak          F
}

// add adds a volume.
//
// Parameters:
//   - m: the mathematical functions.
//   - x: the volume.
func (r *recentLevels[F]) add(m *realMath[F], x F) {
	at, logarithm := r.window.position, m.log2(x)
	r.sum += x
	r.sumOfLog += logarithm
	if r.window.used == len(r.window.samples) {
		r.sum -= F(r.window.samples[at])
		r.sumOfLog -= r.logarithms[at]
	} else {
		r.window.used++
	}
	r.logarithms[at] = logarithm
	r.peak = F(r.window.add(float64(x)))
}

// flatness returns the relation between the geometric mean and the arithmetic mean of the volume, in realDecibels.
//
// Parameters:
//   - m: the mathematical functions.
func (r *recentLevels[F]) flatness(m *realMath[F]) F {
	size := F(r.window.used)
	return realDecibels(m, m.exp2(r.sumOfLog/size)/(r.sum/size))
}

// realDecibels converts a factor to realDecibels.
//
// Parameters:
//   - m: the mathematical functions.
//   - x: the factor.
func realDecibels[F real](m *realMath[F], x F) F { return F(20 * float64(m.log10(x))) }

// stateVariable returns the coefficients of the filter [zeroDelayForm].
//
// Parameters:
//   - g: the tangent of the angle for the frequency.
//   - k: the reciprocal of the quality.
func stateVariable[F real](g, k F) (a [3]F) {
	a[0] = 1 / (1 + F(g*(g+k)))
	a[1] = F(g * a[0])
	a[2] = F(g * a[1])
	return a
}

// equalizer is the filter for one precision.
type equalizer[F real] struct {
	*dynamicEqualizer
	*realMath[F]
	threshold            F // In realDecibels.
	attack, release      F // The speeds for the volume. The speeds for the gain are lower.
	gainAttack, gainDrop F
	a, m                 [3]F // The coefficients of the filter for the volume.
	target, inverseQ     F
	channels             []equalizerChannel[F]
}

// runDynamicEqualizer returns the function that prepares the filter for an input.
//
// Parameters:
//   - d: the options.
func runDynamicEqualizer[F real](d *dynamicEqualizer) func(in *avfilter.Link) change {
	return func(in *avfilter.Link) change {
		rate := F(in.SampleRate)
		e := &equalizer[F]{dynamicEqualizer: d, realMath: mathOf[F](), channels: make([]equalizerChannel[F], in.Layout.Channels)}
		// tangent prepares a frequency for a filter.
		tangent := func(frequency float64) F {
			return e.tan(F(float64(math.Pi*float64(min(F(frequency), rate*0.5))) / float64(rate)))
		}
		// speed converts a time in milliseconds to the part of a change that occurs in one sample.
		speed := func(time float64) float64 { return 1 - libm.Exp(-1/(float64(0.001*time)*float64(rate))) }
		attack, release := speed(d.attack), speed(d.release)
		e.attack, e.release, e.gainAttack, e.gainDrop = F(attack), F(release), F(attack*0.25), F(release*0.25)
		e.threshold = realDecibels(e.realMath, F(d.threshold))
		k := 1 / F(d.quality)
		e.a = stateVariable(tangent(d.frequency), k)
		e.m = [][3]F{{0, k, 0}, {0, 0, 1}, {0, -k, -1}, {1, -k, -2}}[d.kind]
		e.target, e.inverseQ = tangent(d.target), 1/F(d.targetQ)
		for i := range e.channels {
			c := &e.channels[i]
			switch c.threshold = e.threshold; d.detection {
			case detectOn:
				c.threshold = 0 // FFmpeg uses the threshold that it finds only after a command changes this option to off.
			case detectAdaptive:
				c.recent.window, c.recent.logarithms = newLoudWindow(in.SampleRate), make([]F, in.SampleRate)
				c.recent.window.used, c.recent.window.keepEqual = 0, true
			}
		}
		return func(frame *avutil.Frame, disabled bool) {
			eachChannel(frame, func(channel int, samples []F, _ int) {
				c := &e.channels[channel]
				if d.detection == detectAdaptive {
					e.adapt(c, samples)
				}
				e.filter(c, samples, disabled)
			})
		}
	}
}

// adapt finds the threshold for a frame. The threshold changes only if the volume is almost constant.
//
// Parameters:
//   - c: the channel.
//   - samples: the samples.
func (e *equalizer[F]) adapt(c *equalizerChannel[F], samples []F) {
	least := F(0x1p-53)
	if any(e.realMath) == any(singleMath) {
		least = 0x1p-23
	}
	levels := make([]F, len(samples))
	zeroDelayForm(e.a, e.m, &c.analysis, samples, levels)
	for _, x := range levels {
		c.recent.add(e.realMath, max(x, -x, least))
	}
	if c.recent.flatness(e.realMath) >= -3.5 {
		c.threshold = realDecibels(e.realMath, c.recent.peak)
	}
}

// filter changes the samples of a channel.
//
// Parameters:
//   - c: the channel.
//   - samples: the samples.
//   - disabled: tells the function to update only the state.
func (e *equalizer[F]) filter(c *equalizerChannel[F], samples []F, disabled bool) {
	ratio, makeup, most := F(e.ratio), F(e.makeup), F(e.most)
	power := F(1)
	if e.mode < 2 {
		power = -1
	}
	below := e.mode&1 == 0
	near := make([]F, len(samples))
	zeroDelayForm(e.a, e.m, &c.detected, samples, near)
	for i, x := range samples {
		gain := F(1)
		if e.mode >= 0 {
			c.level = approach(c.level, max(near[i], -near[i]), e.attack, e.release)
			difference := realDecibels(e.realMath, c.level) - c.threshold
			if below {
				difference = -difference
			}
			if difference > 0 {
				change := F(limited(makeup+F(difference*ratio), 0, most) * power)
				gain = e.exp10(F(float64(change) / 20))
			}
		}
		gain = approach(c.gain, gain, e.gainAttack, e.gainDrop)
		if gain != c.gain || !c.ready {
			c.gain, c.ready = gain, true
			c.design(e)
		}
		y := []F{x}
		zeroDelayForm(c.a, c.m, &c.filtered, y, y)
		if disabled {
			continue
		}
		if samples[i] = y[0]; e.mode < 0 {
			samples[i] = near[i]
		}
	}
}

// approach moves a value in the direction of a target.
//
// Parameters:
//   - value: the value.
//   - target: the target.
//   - up, down: the speeds for an increase and for a decrease.
func approach[F real](value, target, up, down F) F {
	speed := down
	if target > value {
		speed = up
	}
	return F(speed*target) + F((1-speed)*value)
}

// design calculates the coefficients for the gain.
//
// Parameters:
//   - e: the filter.
func (c *equalizerChannel[F]) design(e *equalizer[F]) {
	gain, k, square := c.gain, e.inverseQ, F(c.gain*c.gain)
	switch e.targetKind {
	case 0:
		k /= gain
		c.a, c.m = stateVariable(e.target, k), [3]F{1, F(k * (square - 1)), 0}
	case 1:
		c.a, c.m = stateVariable(e.target/e.sqrt(gain), k), [3]F{1, F(k * (gain - 1)), square - 1}
	case 2:
		c.a, c.m = stateVariable(F(e.target*e.sqrt(gain)), k), [3]F{square, F(F(k*(1-gain)) * gain), 1 - square}
	}
}
