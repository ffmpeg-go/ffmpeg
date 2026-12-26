// Options that describe immersive audio
// Copyright (c) 2023 James Almer <jamrial@gmail.com>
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

// Ported to Go from libavutil/iamf.c in FFmpeg 9.1.

package iamf

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
)

// largestGain is the limit of the gains in decibels.
const largestGain = 128

// rational reads an option that is a fraction or an expression.
//
// Parameters:
//   - o: the set of options.
//   - name: the name of the option.
//   - value: the value that changes if the set has the option.
//   - low, high: the permitted range.
func rational(o *avutil.Options, name string, value *avutil.Rational, low, high float64) {
	*value = avutil.Option(o, name, *value, func(s string) (avutil.Rational, error) { return parseRational(s, low, high) })
}

// parseRational reads a fraction or an expression.
//
// Parameters:
//   - s: the text.
//   - low, high: the permitted range.
func parseRational(s string, low, high float64) (avutil.Rational, error) {
	var r avutil.Rational
	if num, den, isFraction := strings.Cut(strings.Replace(s, ":", "/", 1), "/"); isFraction {
		n, numErr := strconv.ParseInt(num, 10, 32)
		d, denErr := strconv.ParseInt(den, 10, 32)
		if numErr == nil && denErr == nil {
			r = avutil.Rational{Num: int(n), Den: int(d)}
		}
	}
	if r.Den == 0 {
		v, err := eval.Calculate(s, nil, nil)
		if err != nil {
			return r, err
		}
		r = avutil.FromFloat(v, 1<<24)
	}
	if v := r.Float(); !(v >= low && v <= high) {
		return r, fmt.Errorf("%q is not a number from %g to %g", s, low, high)
	}
	return r, nil
}

// number reads an option that is an integer without a sign.
//
// Parameters:
//   - o: the set of options.
//   - name: the name of the option.
//   - value: the value that changes if the set has the option.
//   - low, high: the permitted range.
func number[T ~uint32](o *avutil.Options, name string, value *T, low, high int) {
	*value = T(o.Int(name, int(*value), low, high))
}

// layout reads an option that is a channel layout.
//
// Parameters:
//   - o: the set of options.
//   - name: the name of the option.
//   - value: the value that changes if the set has the option.
func layout(o *avutil.Options, name string, value *avutil.ChannelLayout) {
	*value = avutil.Option(o, name, *value, avutil.ParseLayout)
}

// annotations reads an option that is a list of descriptions, such as "en-us=Speech:de=Sprache".
//
// Parameters:
//   - o: the set of options.
//   - value: the descriptions that change if the set has the option.
func annotations(o *avutil.Options, value *avutil.Dict) {
	*value = avutil.Option(o, "annotations", *value, func(s string) (avutil.Dict, error) { return avutil.ParseDict(s, "=", ":") })
}

// SetOptions changes the parameter and its first block.
//
// Parameters:
//   - o: the names and the values of the fields, as in FFmpeg.
func (p *Parameter) SetOptions(o *avutil.Options) {
	number(o, "parameter_id", &p.ID, 0, math.MaxUint32)
	number(o, "parameter_rate", &p.Rate, 0, math.MaxUint32)
	number(o, "duration", &p.Duration, 0, math.MaxUint32)
	number(o, "constant_subblock_duration", &p.ConstantDuration, 0, math.MaxUint32)
	if len(p.Blocks) == 0 {
		return
	}
	number(o, "subblock_duration", &p.Blocks[0].Duration, 1, math.MaxUint32)
	switch v := p.Blocks[0].Values.(type) {
	case *MixGain:
		number(o, "animation_type", &v.Animation, 0, int(AnimationBezier))
		rational(o, "start_point_value", &v.Start, -largestGain, largestGain)
		rational(o, "end_point_value", &v.End, -largestGain, largestGain)
		rational(o, "control_point_value", &v.Control, -largestGain, largestGain)
		rational(o, "control_point_relative_time", &v.ControlTime, 0, 1)
	case *Demixing:
		number(o, "dmixp_mode", &v.Mode, 0, 6)
	}
}

// SetOptions changes the fields of the element, but not its layers and parameters.
//
// Parameters:
//   - o: the names and the values of the fields, as in FFmpeg.
func (e *AudioElement) SetOptions(o *avutil.Options) {
	e.Kind = avutil.Choice(o, "audio_element_type", e.Kind, map[string]ElementKind{"channel": ElementChannels, "scene": ElementScene})
	number(o, "default_w", &e.DefaultWeight, 0, 10)
}

// SetOptions changes the fields of the layer.
//
// Parameters:
//   - o: the names and the values of the fields, as in FFmpeg.
func (l *Layer) SetOptions(o *avutil.Options) {
	layout(o, "ch_layout", &l.Layout)
	flags := 0
	if l.ReconGain {
		flags = 1
	}
	l.ReconGain = avutil.Flags(o, "flags", flags, map[string]int{"recon_gain": 1})&1 != 0
	l.GainChannels = avutil.Flags(o, "output_gain_flags", l.GainChannels, map[string]GainChannels{
		"FL": GainFL, "FR": GainFR, "BL": GainBL, "BR": GainBR, "TFL": GainTFL, "TFR": GainTFR,
	})
	rational(o, "output_gain", &l.OutputGain, -largestGain, largestGain)
	l.AmbisonicsMode = avutil.Choice(o, "ambisonics_mode", l.AmbisonicsMode,
		map[string]AmbisonicsMode{"mono": AmbisonicsMono, "projection": AmbisonicsProjection})
	matrix := avutil.List(o, "demixing_matrix", "|", func(s string) (avutil.Rational, error) { return parseRational(s, -1, 1) })
	if matrix != nil {
		l.Matrix = matrix
	}
}

// SetOptions changes the fields of the presentation, but not its submixes.
//
// Parameters:
//   - o: the names and the values of the fields, as in FFmpeg.
func (m *MixPresentation) SetOptions(o *avutil.Options) { annotations(o, &m.Annotations) }

// SetOptions changes the fields of the submix and its gain, but not its elements and layouts.
//
// Parameters:
//   - o: the names and the values of the fields, as in FFmpeg.
func (s *Submix) SetOptions(o *avutil.Options) {
	rational(o, "default_mix_gain", &s.DefaultGain, -largestGain, largestGain)
	s.Output.SetOptions(o)
}

// SetOptions changes the fields of the element and its gain.
//
// Parameters:
//   - o: the names and the values of the fields, as in FFmpeg.
func (e *SubmixElement) SetOptions(o *avutil.Options) {
	e.Headphones = avutil.Choice(o, "headphones_rendering_mode", e.Headphones,
		map[string]HeadphonesMode{"stereo": HeadphonesStereo, "binaural": HeadphonesBinaural})
	rational(o, "default_mix_gain", &e.DefaultGain, -largestGain, largestGain)
	annotations(o, &e.Annotations)
	e.Gain.SetOptions(o)
}

// SetOptions changes the fields of the layout.
//
// Parameters:
//   - o: the names and the values of the fields, as in FFmpeg.
func (l *SubmixLayout) SetOptions(o *avutil.Options) {
	l.Kind = avutil.Choice(o, "layout_type", l.Kind, map[string]LayoutKind{"loudspeakers": LayoutLoudspeakers, "binaural": LayoutBinaural})
	layout(o, "sound_system", &l.System)
	for name, value := range map[string]*avutil.Rational{
		"integrated_loudness": &l.IntegratedLoudness, "digital_peak": &l.DigitalPeak, "true_peak": &l.TruePeak,
		"dialog_anchored_loudness": &l.DialogueLoudness, "album_anchored_loudness": &l.AlbumLoudness,
	} {
		rational(o, name, value, -largestGain, largestGain)
	}
}
