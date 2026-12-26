// the positions of sounds for the filter surround
// Copyright (c) 2017 Paul B Mahol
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

// Ported to Go from libavfilter/af_surround.c in FFmpeg 9.1.

package sound

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// These constants have single precision, because the results must be the same as in FFmpeg.
var (
	singlePi     = float32(math.Pi)
	singleHalfPi = float32(math.Pi / 2)
)

// polar is a complex number with its absolute value and its phase.
type polar struct{ size, phase float32 }

// newPolar converts a complex number.
//
// Parameters:
//   - z: the number.
func newPolar(z tx.Complex[float32]) polar {
	return polar{libm.Hypot32(z.Re, z.Im), libm.Atan232(z.Im, z.Re)}
}

// direction returns the complex number with the absolute value 1.
func (p polar) direction() tx.Complex[float32] {
	return tx.Complex[float32]{Re: libm.Cos32(p.phase), Im: libm.Sin32(p.phase)}
}

// scaled returns the product of a complex number and a real number.
//
// Parameters:
//   - z: the complex number.
//   - factor: the real number.
func scaled(z tx.Complex[float32], factor float32) tx.Complex[float32] {
	return tx.Complex[float32]{Re: z.Re * factor, Im: z.Im * factor}
}

// soundPosition is a position around the listener. The range of the coordinates is -1 to 1. The left side and the front are positive.
type soundPosition struct{ x, y float32 }

// newSoundPosition finds the position of a sound from its parts in two channels.
//
// Parameters:
//   - balance: the difference of the two levels, from -1 to 1.
//   - a, b: the phases of the two parts.
func newSoundPosition(balance, a, b float32) soundPosition {
	phase := absolute(a - b)
	if phase > singlePi {
		phase = 2*singlePi - phase
	}
	return soundPosition{
		x: min(max(balance+float32(balance*max(0, float32(phase*phase)-singleHalfPi)), -1), 1),
		y: min(max(float32(libm.Cos32(float32(balance*singleHalfPi)+singlePi)*libm.Cos32(singleHalfPi-phase/singlePi)*float32(math.Ln10))+1, -1), 1),
	}
}

// edgeDistance returns the distance from the center to the edge of the square with the size 2.
//
// Parameters:
//   - angle: the direction in radians.
func edgeDistance(angle float32) float32 {
	root, tangent := mathOf[float32]().sqrt, libm.Tan32(angle)
	inverse := 1 / tangent
	return min(root(1+float32(tangent*tangent)), root(1+float32(inverse*inverse)))
}

// atPolar returns a position.
//
// Parameters:
//   - angle, radius: the direction and the distance from the center.
func atPolar(angle, radius float32) soundPosition {
	return soundPosition{min(max(libm.Sin32(angle)*radius, -1), 1), min(max(libm.Cos32(angle)*radius, -1), 1)}
}

// widened changes the angle between the two front speakers.
//
// Parameters:
//   - degrees: the angle. The value 90 has no effect.
func (p soundPosition) widened(degrees float32) soundPosition {
	if degrees == 90 {
		return p
	}
	reference := degrees * singlePi / 180
	angle := libm.Atan232(p.x, p.y)
	radius := libm.Hypot32(p.x, p.y) / edgeDistance(angle)
	if absolute(angle) <= math.Pi/4 {
		angle *= reference / singleHalfPi
	} else {
		sign := float32(0)
		switch {
		case angle > 0:
			sign = 1
		case angle < 0:
			sign = -1
		}
		third := 3 * singleHalfPi
		angle = singlePi + float32((float32(-2*singlePi)+reference)*(singlePi-absolute(angle))*sign/third)
	}
	return atPolar(angle, radius*edgeDistance(angle))
}

// focused moves the position to the edge or to the center.
//
// Parameters:
//   - focus: a negative number moves the position to the edge. The value 0 has no effect.
func (p soundPosition) focused(focus float32) soundPosition {
	if focus == 0 {
		return p
	}
	angle := libm.Atan232(p.x, p.y)
	edge := edgeDistance(angle)
	radius := min(max(libm.Hypot32(p.x, p.y)/edge, 0), 1)
	if focus > 0 {
		radius = 1 - libm.Pow32(1-radius, 1+float32(focus*20))
	} else {
		radius = libm.Pow32(radius, 1-float32(focus*20))
	}
	return atPolar(angle, radius*edge)
}

// speaker is a channel at a position.
type speaker struct {
	channel  avutil.Channel
	position soundPosition // The value 0 is the center in this direction.
	spread   [2]float32    // The exponents for the nearness in the two directions.
}

// newSpeakers returns the channels of a layout.
//
// Parameters:
//   - layout: the layout.
//   - spread: the exponents for each channel.
func newSpeakers(layout avutil.ChannelLayout, spread map[avutil.Channel][2]float32) (speakers []speaker) {
	positions := map[string]soundPosition{
		"FL": {1, 1}, "FR": {-1, 1}, "FC": {0, 1}, "LFE": {0, 0}, "BL": {1, -1}, "BR": {-1, -1}, "BC": {0, -1}, "SL": {1, 0}, "SR": {-1, 0},
	}
	for _, channel := range layout.List() {
		speakers = append(speakers, speaker{channel, positions[channel.String()], spread[channel]})
	}
	return speakers
}

// level returns the factor for a sound. It is 1 if the sound comes from the position of the channel.
//
// Parameters:
//   - x, y: the nearness in the two directions, from 0 to 1.
func (s *speaker) level(x, y float32) float32 {
	return libm.Pow32(x, s.spread[0]) * libm.Pow32(y, s.spread[1])
}

// levelAt returns the factor for a sound.
//
// Parameters:
//   - p: the position of the sound.
func (s *speaker) levelAt(p soundPosition) float32 {
	x, y := 1-absolute(p.x), float32((p.y+1)*0.5)
	if s.position.x != 0 {
		x = 0.5 * (float32(s.position.x*p.x) + 1)
	}
	switch {
	case s.position.y == 0:
		y = 1 - absolute(p.y)
	case s.position.y < 0 && s.position.x == 0:
		y = (1 - p.y) * 0.5
	case s.position.y < 0:
		y = 1 - y
	}
	return s.level(x, y)
}

// lowPass returns the factor for low frequencies.
//
// Parameters:
//   - i: the index of the frequency in a spectrum.
func (s *upmixSettings) lowPass(i int) float32 {
	switch f := float32(i); {
	case !s.bass || f >= s.highCut:
		return 0
	case f < s.lowCut:
		return 1
	default:
		return 0.5 * (1 + libm.Cos32(singlePi*(s.lowCut-f)/(s.lowCut-s.highCut)))
	}
}

// frontUpmixer is an [spectrumMixer] for an input with the two front channels. The input can also have one more channel.
type frontUpmixer struct {
	*upmixSettings
	center, bassInput bool // The third channel is the center, or it has the low frequencies.
	speakers          []speaker
	factors           [][]float32 // The mean factors for each output and frequency.
}

// newFrontUpmixer makes the mixer.
//
// Parameters:
//   - settings: the settings.
//   - from, to: the layouts.
//   - size: the number of values in a spectrum.
func newFrontUpmixer(settings *upmixSettings, from, to avutil.ChannelLayout, size int) *frontUpmixer {
	f := &frontUpmixer{upmixSettings: settings, speakers: newSpeakers(to, settings.spread), center: from == layoutNamed("3.0"), bassInput: from == layoutNamed("2.1")}
	found := false
	for _, speaker := range f.speakers {
		f.factors = append(f.factors, make([]float32, size))
		found = found || speaker.channel == lowFrequencies
	}
	settings.bass = settings.bass && found
	return f
}

// mix implements [spectrumMixer].
func (f *frontUpmixer) mix(out, in [][]tx.Complex[float32]) {
	for i, l := range in[0] {
		r := in[1][i]
		left, right := newPolar(l), newPolar(r)
		sum := left.size + right.size
		center := polar{sum * 0.5, libm.Atan232(l.Im+r.Im, l.Re+r.Re)}
		total := libm.Hypot32(left.size, right.size)
		if f.center {
			center = newPolar(in[2][i])
		}
		if sum < leastLevel {
			sum = 1
		}
		position := newSoundPosition((left.size-right.size)/sum, left.phase, right.phase).widened(f.angle).focused(f.focus)
		bass := polar{0, center.phase}
		if f.bassInput {
			bass = newPolar(in[2][i])
		} else if bass.size = float32(f.lowPass(i) * center.size); f.subtract {
			total -= bass.size
		}
		centerDirection := center.direction()
		bassDirection := centerDirection
		if f.bassInput {
			bassDirection = bass.direction()
		}
		leftDirection, rightDirection := left.direction(), right.direction()
		for j := range f.speakers {
			speaker := &f.speakers[j]
			level, direction := total, centerDirection
			switch {
			case speaker.channel == lowFrequencies:
				level, direction = bass.size, bassDirection
			case speaker.channel == frontCenter:
				level = center.size
			case speaker.position.x > 0:
				direction = leftDirection
			case speaker.position.x < 0:
				direction = rightDirection
			}
			factor := float32(1)
			// A channel that comes from the input does not depend on the position.
			if !(f.bassInput && speaker.channel == lowFrequencies || f.center && speaker.channel == frontCenter) {
				factor = speaker.levelAt(position)
			}
			if f.smooth > 0 {
				factor = float32(f.smooth*factor) + float32((1-f.smooth)*f.factors[j][i])
				f.factors[j][i] = factor
			}
			out[j][i] = scaled(direction, level*factor)
		}
	}
}

const (
	// leastLevel is the limit for the sum of two levels. A smaller sum is silence.
	leastLevel = 0.00000001
	// frontCenter is the channel for the center of the front.
	frontCenter avutil.Channel = 2
)

// sideUpmixer is an [spectrumMixer] that makes 8 channels from 5 or 6 channels. It divides each side into three channels.
type sideUpmixer struct {
	*upmixSettings
	bassInput bool // The input has the channel for low frequencies.
	back      bool // The last two channels of the input are the back channels and not the side channels.
	speakers  []speaker
}

// mix implements [spectrumMixer].
func (s *sideUpmixer) mix(out, in [][]tx.Complex[float32]) {
	copy(out[2], in[2])
	rear := 3
	if s.bassInput {
		copy(out[3], in[3])
		rear = 4
	} else {
		for i, v := range in[2] {
			center := newPolar(v)
			out[3][i] = scaled(center.direction(), s.lowPass(i)*center.size)
		}
	}
	for side := range 2 {
		s.mixSide([3][]tx.Complex[float32]{out[side], out[4+side], out[6+side]}, in[side], in[rear+side], s.speakers[side:])
	}
}

// mixSide calculates the channels of one side.
//
// Parameters:
//   - out: the front channel, the back channel and the side channel.
//   - front, rear: the two channels of the input.
//   - speakers: the channels of the output, from the front channel of the side.
func (s *sideUpmixer) mixSide(out [3][]tx.Complex[float32], front, rear []tx.Complex[float32], speakers []speaker) {
	for i, a := range front {
		b := rear[i]
		first, second := newPolar(a), newPolar(b)
		total := libm.Hypot32(first.size, second.size)
		sum, balance := first.size+second.size, float32(0)
		switch {
		case sum >= leastLevel:
			balance = (first.size - second.size) / sum
		case first.size > second.size:
			balance = 1
		case first.size < second.size:
			balance = -1
		}
		position := newSoundPosition(balance, first.phase, second.phase)
		// The new channel is between the two channels of the input.
		back, side := polar{0, libm.Atan232(a.Im+b.Im, a.Re+b.Re)}, second
		if s.back {
			back, side = side, back
		}
		y := (position.y + 1) * 0.5
		out[0][i] = scaled(first.direction(), speakers[0].level(0.5*(position.x+1), y)*total)
		out[1][i] = scaled(back.direction(), speakers[4].level(0.5*(1-position.x), y)*total)
		out[2][i] = scaled(side.direction(), speakers[6].level(1-absolute(position.x), y)*total)
	}
}
