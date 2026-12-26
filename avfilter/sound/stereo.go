// filters that change the stereo image
// Copyright (c) 2015 The FFmpeg Project
// Copyright (c) 2012 VLC authors and VideoLAN
// Copyright (c) 2001-2010 Krzysztof Foltman, Markus Schmidt, Thor Harald Johansen, Vladimir Sadovnikov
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

// Ported to Go from libavfilter/af_extrastereo.c, libavfilter/af_stereowiden.c, libavfilter/af_haas.c and libavfilter/af_stereotools.c in FFmpeg 9.1.

package sound

import (
	"errors"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	registerEffects(
		effectKind{
			name: "extrastereo", description: "Increase difference between stereo audio channels.", options: []string{"m", "c"},
			commands: avfilter.AllOptions,
			timeline: avfilter.GenericTimeline, formats: []avutil.SampleFormat{avutil.SampleFloat}, stereo: true,
			make: func(o *avutil.Options) (processor, error) {
				return stereoEffect[float32]{&extraStereo{factor: float32(o.Float("m", 2.5, -10, 10)), clip: o.Bool("c", true)}}, nil
			},
		},
		effectKind{
			name: "stereowiden", description: "Apply stereo widening effect.", options: []string{"delay", "feedback", "crossfeed", "drymix"},
			commands: avfilter.Except("delay"),
			timeline: avfilter.InternalTimeline, formats: []avutil.SampleFormat{avutil.SampleFloat}, stereo: true,
			make: func(o *avutil.Options) (processor, error) {
				return stereoEffect[float32]{&stereoWidener{
					delay: float32(o.Float("delay", 20, 1, 100)), feedback: float32(o.Float("feedback", 0.3, 0, 0.9)),
					crossfeed: float32(o.Float("crossfeed", 0.3, 0, 0.8)), dry: float32(o.Float("drymix", 0.8, 0, 1)),
				}}, nil
			},
		},
		effectKind{
			name: "haas", description: "Apply Haas Stereo Enhancer.",
			options: []string{
				"level_in", "level_out", "side_gain", "middle_source", "middle_phase", "left_delay", "left_balance", "left_gain",
				"left_phase", "right_delay", "right_balance", "right_gain", "right_phase",
			},
			formats: []avutil.SampleFormat{avutil.SampleDouble}, stereo: true,
			make: func(o *avutil.Options) (processor, error) { return stereoEffect[float64]{newHaas(o)}, nil },
		},
		effectKind{
			name: "stereotools", description: "Apply various stereo tools.",
			commands: avfilter.AllOptions,
			options: []string{
				"level_in", "level_out", "balance_in", "balance_out", "softclip", "mutel", "muter", "phasel", "phaser", "mode", "slev",
				"sbal", "mlev", "mpan", "base", "delay", "sclevel", "phase", "bmode_in", "bmode_out",
			},
			timeline: avfilter.InternalTimeline, formats: []avutil.SampleFormat{avutil.SampleDouble}, stereo: true,
			make: func(o *avutil.Options) (processor, error) { return stereoEffect[float64]{newStereoTools(o)}, nil },
		},
	)
}

// extraStereo multiplies the difference between the channels.
type extraStereo struct {
	factor float32
	clip   bool
}

// configure implements [pairProcessor].
func (e *extraStereo) configure(*avfilter.Link) error { return nil }

// pair implements [pairProcessor].
func (e *extraStereo) pair(left, right float32) (float32, float32) {
	mean := float32((left + right) / 2)
	left, right = mean+float32(e.factor*(left-mean)), mean+float32(e.factor*(right-mean))
	if e.clip {
		left, right = min(max(left, -1), 1), min(max(right, -1), 1)
	}
	return left, right
}

// stereoWidener subtracts the other channel, and the other channel with a delay.
type stereoWidener struct {
	delay                    float32 // The unit is a millisecond.
	feedback, crossfeed, dry float32
	last                     [][2]float32 // The last pairs of samples.
	oldest                   int
}

// configure implements [pairProcessor].
func (s *stereoWidener) configure(in *avfilter.Link) error {
	size := int(math.RoundToEven(float64(float32(s.delay*float32(in.SampleRate)) / 1000)))
	if size == 0 {
		return errors.New("the delay is too short")
	}
	s.last = make([][2]float32, size)
	return nil
}

// inherit implements [heir].
func (s *stereoWidener) inherit(previous any) {
	old := previous.(*stereoWidener)
	s.last, s.oldest = old.last, old.oldest
}

// pair implements [pairProcessor].
func (s *stereoWidener) pair(left, right float32) (float32, float32) {
	past := &s.last[s.oldest]
	s.oldest = wrap(s.oldest+1, len(s.last))
	a := float32(s.dry*left) - float32(s.crossfeed*right) - float32(s.feedback*past[1])
	b := float32(s.dry*right) - float32(s.crossfeed*left) - float32(s.feedback*past[0])
	*past = [2]float32{left, right}
	return a, b
}

// haas adds copies of the sound with different short delays to the two channels.
type haas struct {
	levelIn, levelOut, sideGain float64
	source                      int // The input: left, right, the mean value, or one half of the difference.
	invert                      bool
	sides                       [2]haasSide
	last                        []float64
	newest                      int
}

// haasSide is a copy of the sound.
type haasSide struct {
	delay       float64 // The unit is a millisecond.
	samples     int
	left, right float64 // The volumes in the two channels.
}

// newHaas makes the filter haas.
//
// Parameters:
//   - o: the options.
func newHaas(o *avutil.Options) *haas {
	// side reads the options for a copy.
	side := func(name string, delay, balance float64, phase bool) haasSide {
		s := haasSide{delay: o.Float(name+"_delay", delay, 0, 40)}
		balance, volume := float64((o.Float(name+"_balance", balance, -1, 1)+1)/2), o.Float(name+"_gain", 1, 0.015625, 64)
		s.left, s.right = balance*volume, (1-balance)*volume
		if !o.Bool(name+"_phase", phase) {
			s.left, s.right = -s.left, -s.right
		}
		return s
	}
	return &haas{
		levelIn: o.Float("level_in", 1, 0.015625, 64), levelOut: o.Float("level_out", 1, 0.015625, 64),
		sideGain: o.Float("side_gain", 1, 0.015625, 64), invert: o.Bool("middle_phase", false),
		source: o.NamedInt("middle_source", 2, 0, 3, map[string]int{"left": 0, "right": 1, "mid": 2, "side": 3}),
		sides:  [2]haasSide{side("left", 2.05, -1, false), side("right", 2.12, 1, true)},
	}
}

// configure implements [pairProcessor].
func (h *haas) configure(in *avfilter.Link) error {
	size := 0
	for i := range h.sides {
		s := &h.sides[i]
		s.samples = int(s.delay * 0.001 * float64(in.SampleRate))
		size = max(size, s.samples+1)
	}
	h.last = make([]float64, size)
	return nil
}

// pair implements [pairProcessor].
func (h *haas) pair(left, right float64) (float64, float64) {
	var middle float64
	switch h.source {
	case 0:
		middle = left
	case 1:
		middle = right
	case 2:
		middle = (left + right) * 0.5
	case 3:
		middle = (left - right) * 0.5
	}
	middle *= h.levelIn
	h.last[h.newest] = middle
	first := h.last[wrap(h.newest+len(h.last)-h.sides[0].samples, len(h.last))] * h.sideGain
	second := h.last[wrap(h.newest+len(h.last)-h.sides[1].samples, len(h.last))] * h.sideGain
	h.newest = wrap(h.newest+1, len(h.last))
	if h.invert {
		middle = -middle
	}
	left = float64(first*h.sides[0].left) - float64(second*h.sides[1].left)
	right = float64(second*h.sides[1].right) - float64(first*h.sides[0].right)
	return (middle + left) * h.levelOut, (middle + right) * h.levelOut
}

// stereoMode selects the input and the output of the filter stereotools. "lr" is left and right, and "ms" is middle and side.
type stereoMode int

const (
	leftRight stereoMode = iota
	leftRightToMiddleSide
	middleSideToLeftRight
	leftOnly
	rightOnly
	sumOnly
	exchanged
	middleSideToLeft
	middleSideToRight
	middleSideExchanged
	differenceOnly
)

// stereoTools changes the volumes, the phases and the mix of the channels.
type stereoTools struct {
	levelIn, levelOut         float64
	balanceIn, balanceOut     [2]float64 // The factors for the two channels.
	clip                      bool
	clipLevel, clipScale      float64
	mode                      stereoMode
	middleLevel, sideLevel    float64
	middleLeft, middleRight   float64 // The factors for the middle signal in the two channels.
	sideLeft, sideRight       float64
	signs                     [2]float64 // These factors stop a channel or invert its phase.
	base, delay, cosine, sine float64
	last                      [][2]float64
	newest, samples           int
}

// newStereoTools makes the filter stereotools.
//
// Parameters:
//   - o: the options.
func newStereoTools(o *avutil.Options) *stereoTools {
	balanceModes := map[string]int{"balance": 0, "amplitude": 1, "power": 2}
	s := &stereoTools{
		levelIn: o.Float("level_in", 1, 0.015625, 64), levelOut: o.Float("level_out", 1, 0.015625, 64),
		balanceIn:  balanceFactors(o.Float("balance_in", 0, -1, 1), o.NamedInt("bmode_in", 0, 0, 2, balanceModes)),
		balanceOut: balanceFactors(o.Float("balance_out", 0, -1, 1), o.NamedInt("bmode_out", 0, 0, 2, balanceModes)),
		clip:       o.Bool("softclip", false), clipLevel: o.Float("sclevel", 1, 1, 100),
		mode: stereoMode(o.NamedInt("mode", 0, 0, 10, map[string]int{
			"lr>lr": int(leftRight), "lr>ms": int(leftRightToMiddleSide), "ms>lr": int(middleSideToLeftRight), "lr>ll": int(leftOnly),
			"lr>rr": int(rightOnly), "lr>l+r": int(sumOnly), "lr>rl": int(exchanged), "ms>ll": int(middleSideToLeft),
			"ms>rr": int(middleSideToRight), "ms>rl": int(middleSideExchanged), "lr>l-r": int(differenceOnly),
		})),
		middleLevel: o.Float("mlev", 1, 0.015625, 64), sideLevel: o.Float("slev", 1, 0.015625, 64),
		base: o.Float("base", 0, -1, 1), delay: o.Float("delay", 0, -20, 20),
	}
	middle, side, angle := 1+o.Float("mpan", 0, -1, 1), 1+o.Float("sbal", 0, -1, 1), o.Float("phase", 0, 0, 360)/180*math.Pi
	s.middleLeft, s.middleRight, s.sideLeft, s.sideRight = min(1, 2-middle), min(1, middle), min(1, 2-side), min(1, side)
	s.clipScale, s.cosine, s.sine = 1/libm.Atan2(s.clipLevel, 1), libm.Cos(angle), libm.Sin(angle)
	if s.base < 0 {
		s.base *= 0.5
	}
	for i, names := range [2][2]string{{"mutel", "phasel"}, {"muter", "phaser"}} {
		s.signs[i] = 1
		if o.Bool(names[0], false) {
			s.signs[i] = 0
		}
		if o.Bool(names[1], false) {
			s.signs[i] = -s.signs[i]
		}
	}
	return s
}

// balanceFactors returns the factors for the two channels.
//
// Parameters:
//   - balance: the balance. A negative value makes the right channel quieter.
//   - mode: 0 makes one channel quieter, 1 also makes the other channel louder, and 2 keeps the product of the factors.
func balanceFactors(balance float64, mode int) [2]float64 {
	left, right := 1-max(0, balance), 1+min(0, balance)
	switch {
	case mode == 1:
		difference := left - right
		left, right = 1+difference, 1-difference
	case mode == 2 && balance < 0:
		right = max(0.5, right)
		left = 1 / right
	case mode == 2 && balance > 0:
		left = max(0.5, left)
		right = 1 / left
	}
	return [2]float64{left, right}
}

// configure implements [pairProcessor].
func (s *stereoTools) configure(in *avfilter.Link) error {
	s.samples = int(float64(in.SampleRate)*(math.Abs(s.delay)/1000)) / 2
	s.last = make([][2]float64, (in.SampleRate+9)/10/2+1)
	return nil
}

// mix returns the two channels for a middle signal and a side signal.
//
// Parameters:
//   - middle, side: the signals.
func (s *stereoTools) mix(middle, side float64) (left, right float64) {
	middle, side = middle*s.middleLevel, side*s.sideLevel
	return float64(middle*s.middleLeft) + float64(side*s.sideLeft), float64(middle*s.middleRight) - float64(side*s.sideRight)
}

// route applies the mode.
//
// Parameters:
//   - left, right: the samples.
func (s *stereoTools) route(left, right float64) (float64, float64) {
	switch s.mode {
	case leftRight:
		return s.mix((left+right)*0.5, (left-right)*0.5)
	case leftRightToMiddleSide:
		left, right = float64(left*s.sideLeft), float64(right*s.sideRight)
		return 0.5 * (left + right) * s.middleLevel, 0.5 * (left - right) * s.sideLevel
	case middleSideToLeftRight:
		return s.mix(left, right)
	case leftOnly:
		return left, left
	case rightOnly:
		return right, right
	case sumOnly:
		mean := (left + right) * 0.5
		return mean, mean
	case exchanged:
		return s.mix((right+left)*0.5, (right-left)*0.5)
	case middleSideToLeft:
		left, _ = s.mix(left, right)
		return left, left
	case middleSideToRight:
		_, right = s.mix(left, right)
		return right, right
	case middleSideExchanged:
		left, right = s.mix(left, right)
		return right, left
	}
	difference := (left - right) * 0.5
	return difference, difference
}

// inherit implements [heir].
func (s *stereoTools) inherit(previous any) {
	old := previous.(*stereoTools)
	s.last, s.newest = old.last, old.newest
}

// pair implements [pairProcessor].
func (s *stereoTools) pair(left, right float64) (float64, float64) {
	left, right = left*s.levelIn*s.balanceIn[0], right*s.levelIn*s.balanceIn[1]
	if s.clip {
		left, right = s.clipScale*libm.Atan2(left*s.clipLevel, 1), s.clipScale*libm.Atan2(right*s.clipLevel, 1)
	}
	left, right = s.route(left, right)
	left, right = left*s.signs[0], right*s.signs[1]

	s.last[s.newest] = [2]float64{left, right}
	past := &s.last[wrap(s.newest+len(s.last)-s.samples, len(s.last))]
	if s.newest = wrap(s.newest+1, len(s.last)); s.delay > 0 {
		right = past[1]
	} else if s.delay < 0 {
		left = past[0]
	}

	left, right = left+float64(s.base*left)-float64(s.base*right), right+float64(s.base*right)-float64(s.base*left)
	left, right = float64(left*s.cosine)-float64(right*s.sine), float64(left*s.sine)+float64(right*s.cosine)
	return left * s.balanceOut[0] * s.levelOut, right * s.balanceOut[1] * s.levelOut
}
