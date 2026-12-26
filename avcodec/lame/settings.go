// LAME, settings of the encoder
// Copyright (c) 1999-2000 Mark Taylor
// Copyright (c) 2000-2005 Takehiro Tominaga
// Copyright (c) 2000-2017 Robert Hegemann
// Copyright (c) 2000-2008 Gabriel Bouvigne
// Copyright (c) 2000-2005 Alexander Leidinger
// Copyright (c) 1999 Albert L Faber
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

// Ported to Go from libmp3lame/lame.c, libmp3lame/presets.c and libmp3lame/util.c in LAME 3.100.

package lame

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec/mpegaudio"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// rateMode tells how the encoder controls the bit rate.
type rateMode int

const (
	constantRate rateMode = iota // All frames have the same bit rate.
	averageRate                  // The bit rate changes, but it has a given average.
	variableRate                 // The bit rate is a result of the quality.
)

// request contains the selections of the user.
type request struct {
	channels, sampleRate int
	joint                bool // Permit mid and side channels.
	mode                 rateMode
	bitRate              int     // In kbit/s, for a constant or an average bit rate. Zero selects the default.
	level                float32 // The quality for a variable bit rate, from 0 (best) to 9.999.
	effort               int     // The quality of the algorithms from 0 (best and slowest) to 9, or -1 for the default.
	cutoff               int     // The highest frequency in Hz. Zero selects the default.
	reservoir            bool
	copyright, original  bool
	strict               bool // Limit the size of the reservoir to the value in the standard.
}

// settings contains the constant parameters of an encoder. It is SessionConfig_t in LAME, together with the parameters in
// lame_global_flags that have an effect.
type settings struct {
	channels   int
	sampleRate int
	version    int // 1 for MPEG-1, and 0 for the lower sample rates.
	granules   int // The number of granules in a frame.
	sideSize   int // The number of bytes of a header and its side information.
	long       [longBands + 1]int
	short      [shortBands + 1]int

	header mpegaudio.Header // The header without the fields that change in each frame.

	control       rateMode
	rates         [mpegaudio.LastBitRate + 1]int // The bit rates in kbit/s by the number in a header.
	bitRate       int                            // In kbit/s.
	constantIndex int                            // The number of a constant bit rate in a header.
	maxIndex      int                            // The largest number of a bit rate.
	useReservoir  bool
	bufferLimit   int // The largest number of bits of a frame and the reservoir.

	noiseShaping  int  // 0: none, 1: scale factors with fine steps, 2: also coarse steps.
	amplification int  // The bands to amplify: 0: all with noise, 1: those with much noise, 2: the one with the most noise.
	bestHuffman   bool // Look for the best division of the regions.
	fullSearch    bool
	substep       bool // Set some of the small values to zero in bands with little noise.

	bandpass      [32]float32 // The gains of the bands of the polyphase filter.
	scale         float32     // The gain of the input.
	attack        [4]float32  // The energy ratios that show an attack: left, right, mid and side.
	msFactor      float32     // The limit for the masking thresholds of mid and side. It is msfix in LAME.
	maskSlope     float32     // The change of the masking from the low to the high frequencies, in dB.
	minValue      float32     // It has an effect on the tonality of the bands of the psychoacoustic model.
	temporal      bool        // Use the temporal masking effect.
	maskAdjust    float32     // Added to the noise thresholds for long blocks, in dB.
	maskAdjustS   float32     // The same for short blocks.
	highBand      bool        // Use a mean value for the highest frequencies, which have no scale factor.
	highAdjust    float32     // The change of the masking for these frequencies in dB.
	quietCurve    float32     // The shape of the threshold in quiet.
	quietHigh     bool        // Use the threshold in quiet only for frequencies from 3410 Hz.
	quietOffset   float32     // Added to the threshold in quiet, in dB.
	quietFactor   float32     // The offset as a factor.
	quietFixed    float32     // The level of the loudest sample in dB, for the threshold in quiet. Zero if it has no effect.
	quietLoudness float32     // The influence of the loudness on the threshold in quiet.
}

// averagePreset contains the settings that a constant or an average bit rate selects.
type averagePreset struct {
	rate       int // In kbit/s.
	lowpass    int // In Hz.
	msFactor   float32
	attack     float32
	attackSide float32
	scale      float32
	mask       float32
	quietLower float32
	quietCurve float32
	coarse     bool // Use the coarse steps of the scale factors.
}

// averagePresets is abr_switch_map in LAME, with the lowpass frequencies of the function optimum_bandwidth.
var averagePresets = [...]averagePreset{
	{8, 2000, 0, 6.60, 145, 0.95, 0, -30.0, 11, true},
	{16, 3700, 0, 6.60, 145, 0.95, 0, -25.0, 11, true},
	{24, 3900, 0, 6.60, 145, 0.95, 0, -20.0, 11, true},
	{32, 5500, 0, 6.60, 145, 0.95, 0, -15.0, 11, true},
	{40, 7000, 0, 6.60, 145, 0.95, 0, -10.0, 11, true},
	{48, 7500, 0, 6.60, 145, 0.95, 0, -10.0, 11, true},
	{56, 10000, 0, 6.60, 145, 0.95, 0, -6.0, 11, true},
	{64, 11000, 0, 6.60, 145, 0.95, 0, -2.0, 11, true},
	{80, 13500, 0, 6.60, 145, 0.95, 0, .0, 8, true},
	{96, 15100, 2.50, 6.60, 145, 0.95, 0, 1.0, 5.5, true},
	{112, 15600, 2.25, 6.60, 145, 0.95, 0, 2.0, 4.5, true},
	{128, 17000, 1.95, 6.40, 140, 0.95, 0, 3.0, 4, true},
	{160, 17500, 1.79, 6.00, 135, 0.95, -2, 5.0, 3.5, true},
	{192, 18600, 1.49, 5.60, 125, 0.97, -4, 7.0, 3, false},
	{224, 19400, 1.25, 5.20, 125, 0.98, -6, 9.0, 2, false},
	{256, 19700, 0.97, 5.20, 125, 1.00, -8, 10.0, 1, false},
	{320, 20500, 0.90, 5.20, 125, 1.00, -10, 12.0, 0, false},
}

// nearestPreset returns the preset with the nearest bit rate.
//
// Parameters:
//   - rate: the bit rate in kbit/s.
func nearestPreset(rate int) *averagePreset {
	rate &= math.MaxUint16
	for i := range averagePresets[1:] {
		low, high := &averagePresets[i], &averagePresets[i+1]
		if high.rate > rate {
			if high.rate-rate > rate-low.rate {
				return low
			}
			return high
		}
	}
	return &averagePresets[len(averagePresets)-1]
}

// variablePreset contains the settings that a level of the variable bit rate selects.
type variablePreset struct {
	lowpass       int  // In Hz.
	noHigh        bool // Do not use a mean value for the highest frequencies.
	attack        float32
	attackSide    float32
	mask, maskS   float32
	quietLower    float32
	quietCurve    float32
	quietLoudness float32
	highAdjust    int // In units of 0.25 dB.
	msFactor      float32
	minValue      float32
	quietFixed    float32
}

// variablePresets is vbr_mt_psy_switch_map in LAME, with the lowpass frequencies of the function lame_init_params. The last
// element is only for the interpolation.
var variablePresets = [...]variablePreset{
	{24000, false, 4.20, 25.0, -6.8, -6.8, 7.1, 1, 0, 31, 1.000, 5, 100},
	{19500, false, 4.20, 25.0, -4.8, -4.8, 5.4, 1.4, -1, 27, 1.122, 5, 98},
	{18500, false, 4.20, 25.0, -2.6, -2.6, 3.7, 2.0, -3, 23, 1.288, 5, 97},
	{18000, true, 4.20, 25.0, -1.6, -1.6, 2.0, 2.0, -5, 18, 1.479, 5, 96},
	{17500, true, 4.20, 25.0, -0.0, -0.0, 0.0, 2.0, -8, 12, 1.698, 5, 95},
	{17000, true, 4.20, 25.0, 1.3, 1.3, -6, 3.5, -11, 8, 1.950, 5, 94.2},
	{16500, true, 4.50, 100.0, 2.2, 2.3, -12.0, 6.0, -14, 4, 2.239, 3, 93.9},
	{15600, true, 4.80, 200.0, 2.7, 2.7, -18.0, 9.0, -17, 0, 2.570, 1, 93.6},
	{15200, true, 5.30, 300.0, 2.8, 2.8, -21.0, 10.0, -23, 0, 2.951, 0, 93.3},
	{7230, true, 6.60, 300.0, 2.8, 2.8, -23.0, 11.0, -25, 0, 3.388, 0, 93.3},
	{3950, true, 25.00, 300.0, 2.8, 2.8, -25.0, 12.0, -27, 0, 3.500, 0, 93.3},
}

// newSettings calculates the parameters from the selections of the user. It is lame_init_params in LAME.
//
// Parameters:
//   - r: the selections. The sample rate must be correct for the format.
func newSettings(r request) (*settings, error) {
	s := &settings{
		channels: r.channels, sampleRate: r.sampleRate, granules: 1, control: r.mode, useReservoir: r.reservoir,
		maxIndex: mpegaudio.LastBitRate, bitRate: r.bitRate, scale: 1, quietLoudness: 1,
	}
	if r.sampleRate >= 32000 {
		s.version, s.granules = 1, 2
	} else if r.sampleRate < 16000 {
		s.maxIndex = 8
	}
	header, err := mpegaudio.NewHeader(r.sampleRate, r.channels, 0)
	if err != nil {
		return nil, err
	}
	header.Copyright, header.Original = r.copyright, r.original
	if r.channels == 2 && r.joint {
		header.Mode = mpegaudio.JointStereo
	}
	s.header = header
	s.rates = mpegaudio.BitRates(header.LowRate)
	s.long, s.short = mpegaudio.BandEdges(header.RateIndex)
	s.sideSize = [2][2]int{{4 + 9, 4 + 17}, {4 + 17, 4 + 32}}[s.version][r.channels-1]

	lowpass := r.cutoff
	effort := r.effort
	if effort < 0 {
		effort = 3
	}
	if r.mode == variableRate {
		s.applyLevel(r.level, &lowpass)
		if effort = min(effort, 7); effort < 5 {
			effort = 0
		}
	} else {
		s.applyBitRate(&lowpass)
	}
	s.applyEffort(effort)

	if lowpass > 0 {
		s.setLowpass(min(lowpass, r.sampleRate/2))
	} else {
		s.setLowpass(r.sampleRate / 2)
	}
	s.quietFactor = libm.Pow32(10, s.quietOffset*0.1)
	s.bufferLimit = maxGranuleBits * (s.version + 1)
	if r.strict {
		s.bufferLimit = s.frameBits(s.rates[s.maxIndex], false)
	}
	return s, nil
}

// joint tells if the encoder can use mid and side channels.
func (s *settings) joint() bool { return s.header.Mode == mpegaudio.JointStereo }

// btoi returns 1 for true and 0 for false.
//
// Parameters:
//   - v: the value.
func btoi(v bool) int {
	if v {
		return 1
	}
	return 0
}

// frameBits returns the number of bits of a frame.
//
// Parameters:
//   - rate: the bit rate in kbit/s.
//   - padding: true if the frame has one more byte.
func (s *settings) frameBits(rate int, padding bool) int {
	return 8 * ((s.version+1)*72000*rate/s.sampleRate + btoi(padding))
}

// applyBitRate selects the settings for a constant or an average bit rate.
//
// Parameters:
//   - lowpass: the lowpass frequency. The function sets it if it is zero.
func (s *settings) applyBitRate(lowpass *int) {
	rates := s.rates[:s.maxIndex+1]
	if s.control == averageRate {
		s.bitRate = min(max(s.bitRate, rates[1]), rates[s.maxIndex])
	} else if s.bitRate == 0 {
		// The default is a compression ratio of 11.025.
		const ratio float32 = 11.025
		s.bitRate = rates[s.nearestRate(int(float64(s.sampleRate*16*s.channels)/(1e3*float64(ratio))))]
	}
	if *lowpass == 0 {
		*lowpass = nearestPreset(s.bitRate).lowpass
		if s.channels == 1 {
			*lowpass = *lowpass * 3 / 2
		}
	}
	*lowpass = min(*lowpass, 20500)
	if s.control == constantRate {
		s.constantIndex = s.nearestRate(s.bitRate)
		s.bitRate = rates[s.constantIndex]
	}

	p := nearestPreset(s.bitRate)
	s.noiseShaping = 1 + btoi(p.coarse)
	if s.msFactor = p.msFactor; s.msFactor == 0 {
		s.msFactor = 3.5
	}
	s.maskSlope = maskSlopes[4]
	s.attack = [4]float32{p.attack, p.attack, p.attack, p.attackSide}
	s.scale = p.scale
	s.maskAdjust, s.maskAdjustS = p.mask, float32(float64(p.mask)*1.1)
	s.quietOffset, s.quietCurve = 0-p.quietLower, p.quietCurve
	s.minValue = float32(5 * (float64(p.rate) / 320))
	s.temporal = true
}

// maskSlopes contains the values of maskSlope for each level of the variable bit rate. The value for a constant or an average bit
// rate is that of level 4.
var maskSlopes = [11]float32{-7.4, -7.4, -7.4, -9.5, -7.4, -6.1, -5.5, -4.7, -4.7, -4.7, -4.7}

// nearestRate returns the number of the bit rate that is nearest to a value.
//
// Parameters:
//   - rate: the value in kbit/s.
func (s *settings) nearestRate(rate int) int {
	best := 1
	for i, v := range s.rates[:s.maxIndex+1] {
		if i > 0 && max(v-rate, rate-v) < max(s.rates[best]-rate, rate-s.rates[best]) {
			best = i
		}
	}
	return best
}

// applyLevel selects the settings for a variable bit rate.
//
// Parameters:
//   - level: the level from 0 to 9.999.
//   - lowpass: the lowpass frequency. The function sets it if it is zero.
func (s *settings) applyLevel(level float32, lowpass *int) {
	at := int(level)
	p, q, x := &variablePresets[at], &variablePresets[at+1], level-float32(at)
	mix := func(a, b float32) float32 { return a + float32(x*(b-a)) }
	if *lowpass == 0 {
		*lowpass = int(float64(p.lowpass) + float64(float64(x)*float64(q.lowpass-p.lowpass)))
	}
	*lowpass = min(*lowpass, 24000)
	s.highBand = !p.noHigh && s.sampleRate > 44000
	attack := mix(p.attack, q.attack)
	s.attack = [4]float32{attack, attack, attack, mix(p.attackSide, q.attackSide)}
	s.maskAdjust, s.maskAdjustS = mix(p.mask, q.mask), mix(p.maskS, q.maskS)
	s.quietOffset, s.quietCurve = 0-mix(p.quietLower, q.quietLower), mix(p.quietCurve, q.quietCurve)
	s.quietLoudness = float32(math.Pow(10, float64(mix(p.quietLoudness, q.quietLoudness))/-10))
	s.quietHigh = true
	s.highAdjust = 0.25 * float32(int(mix(float32(p.highAdjust), float32(q.highAdjust))))
	s.msFactor = mix(p.msFactor, q.msFactor)
	s.minValue = mix(p.minValue, q.minValue)
	if s.maskSlope = maskSlopes[0]; at >= 4 {
		s.maskSlope = maskSlopes[at] + float32(x*(maskSlopes[at]-maskSlopes[at+1]))
	}
	s.quietFixed = mix(p.quietFixed, q.quietFixed)
}

// applyEffort selects the algorithms. It is lame_init_qval in LAME.
//
// Parameters:
//   - effort: the quality from 0 (best) to 9.
func (s *settings) applyEffort(effort int) {
	if effort >= 7 {
		s.noiseShaping = 0
		return
	}
	s.noiseShaping = max(s.noiseShaping, 1)
	s.bestHuffman = effort <= 4
	s.substep = effort <= 2
	s.fullSearch = effort == 0
	switch {
	case effort <= 1:
		s.amplification = 2
	case effort <= 3:
		s.amplification = 1
	}
}

// setLowpass calculates the gains of the bands of the polyphase filter. It is lame_init_params_ppflt in LAME.
//
// Parameters:
//   - frequency: the lowpass frequency in Hz.
func (s *settings) setLowpass(frequency int) {
	for i := range s.bandpass {
		s.bandpass[i] = 1
	}
	if frequency >= s.sampleRate/2 {
		return
	}
	cutoff := float32(2*frequency) / float32(s.sampleRate)
	first := 0 // The first band that is not in the output.
	for first < 32 && float32(float64(first)/31) < cutoff {
		first++
	}
	low, high := float32((float64(first)-.75)/31), float32(float64(first)/31)
	for i := range s.bandpass {
		switch x := float32(float64(float32(i)/31-low) / (float64(high-low) + 1e-20)); {
		case x > 1:
			s.bandpass[i] = 0
		case x > 0:
			s.bandpass[i] = float32(libm.Cos(math.Pi / 2 * float64(x)))
		}
	}
}
