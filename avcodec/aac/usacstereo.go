// Stereo tools of USAC
// Copyright (c) 2024 Lynne <dev@lynne.ee>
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

// Ported to Go from libavcodec/aac/aacdec_usac.c in FFmpeg 9.1.

package aac

import "github.com/avsuite-go/ffmpeg/internal/bitio"

// usacStereo tells how the two channels of a pair depend on each other.
type usacStereo uint8

const (
	stereoSeparate  usacStereo = iota
	stereoSelected             // Some bands contain the sum and the difference of the channels.
	stereoSums                 // All bands contain the sum and the difference.
	stereoPredicted            // The decoder predicts one channel from the other channel.
)

// stereoPredictor predicts the difference of two channels from their sum, or the opposite. The prediction can use the
// imaginary part of the sum, which the decoder estimates from the coefficients.
type stereoPredictor struct {
	isUsed       [maxTypes]bool // The index of a band is the same as that of its gain.
	isOpposite   bool           // The first channel contains the difference.
	hasImaginary bool
	usesLast     bool // The imaginary part also depends on the last frame.

	factors, lastFactors [maxTypes][2]float32 // The real and the imaginary part of the factor for each band.

	sum, lastSum, imaginary [1024]float32
}

// predictedBandSize is the number of bands that have one factor in common.
const predictedBandSize = 2

// keepFactors keeps the factors for the next frame.
func (p *stereoPredictor) keepFactors() { p.lastFactors = p.factors }

// read reads the data for the prediction.
//
// Parameters:
//   - r: the stream.
//   - l: the layout of the first channel.
//   - bands: the number of bands in each group.
//   - lastGroups: the number of groups in the last frame.
//   - isIndependent: true if the frame does not use the last frame.
func (p *stereoPredictor) read(r *bitio.Reader, l *layout, bands, lastGroups int, isIndependent bool) {
	isSelected := !r.Flag()
	for g := range l.groups {
		for band := range bands {
			if i := g*bands + band; band%predictedBandSize == 0 {
				p.isUsed[i] = !isSelected || r.Flag()
			} else {
				p.isUsed[i] = p.isUsed[i-1]
			}
		}
	}
	p.isOpposite, p.hasImaginary = r.Flag(), r.Flag()
	p.usesLast = p.hasImaginary && !isIndependent && r.Flag()
	isOverTime := !isIndependent && r.Flag()

	// add returns a part of a factor with the difference in the stream.
	add := func(v float32) float32 { return v + float32(float32(scaleZero-int(r.VLC(scaleBook)))*0.1) }
	for g := range l.groups {
		for band := range bands {
			i := g*bands + band
			if band%predictedBandSize != 0 {
				p.factors[i] = p.factors[i-1]
				continue
			}
			var factor [2]float32
			switch {
			case !isOverTime:
				if band > 0 {
					factor = p.factors[i-1]
				}
			case g > 0:
				factor = p.factors[i-bands]
			case l.sequence == eightShort && l.previous == eightShort:
				factor = p.lastFactors[(lastGroups-1)*bands+band]
			default:
				factor = p.lastFactors[band]
			}
			if !p.isUsed[i] {
				p.factors[i] = [2]float32{}
				continue
			}
			factor[0] = add(factor[0])
			if p.hasImaginary {
				factor[1] = add(factor[1])
			}
			p.factors[i] = factor
		}
	}
}

// readStereo reads the data that is for the two channels of a pair.
//
// Parameters:
//   - c: the description of the element.
//   - e: the element.
func (d usacDecoder) readStereo(c *usacElement, e *element[float32]) error {
	r, s, p := &d.bits, e.usac, &e.usac.predictor
	first, second := &e.channels[0], &e.channels[1]
	clear(p.factors[:])
	if s.channels[0].isSpeech || s.channels[1].isSpeech {
		return nil
	}
	hasShaping := r.Flag()
	s.isCommon = r.Flag()
	if !s.isCommon || d.isKey {
		clear(p.lastFactors[:])
	}
	if s.isCommon {
		if err := d.readCommonLayout(e); err != nil {
			return err
		}
		s.stereoBands = max(first.bands, second.bands)
		s.stereo = usacStereo(r.Bits(2))
		if s.stereo == stereoPredicted {
			if c.stereo == stereoUsual {
				p.read(r, &first.layout, s.stereoBands, s.lastGroups, d.isKey)
			}
		} else {
			for i := range e.hasSum[:first.groups*s.stereoBands] {
				e.hasSum[i] = s.stereo == stereoSums || s.stereo == stereoSelected && r.Flag()
			}
		}
	}
	if c.hasWarp {
		return errWarp
	}

	s.isShapedAtEnd = false
	if !hasShaping {
		return nil
	}
	isShared := s.isCommon && r.Flag()
	s.isShapedAtEnd = r.Flag()
	if isShared {
		if err := d.readShaping(&first.shaping, &first.layout); err != nil {
			return err
		}
		first.shaping.isPresent = true
		second.shaping = first.shaping
		return nil
	}
	if r.Flag() {
		s.channels[0].hasFilters, s.channels[1].hasFilters = true, true
	} else {
		s.channels[1].hasFilters = r.Flag()
		s.channels[0].hasFilters = !s.channels[1].hasFilters
	}
	return nil
}

// readCommonLayout reads the windows and the bands of two channels that have the same windows.
//
// Parameters:
//   - e: the element.
func (d usacDecoder) readCommonLayout(e *element[float32]) error {
	r, s := &d.bits, e.usac
	first, second := &e.channels[0].layout, &e.channels[1].layout
	d.readWindow(first)
	second.previous, second.sequence = second.sequence, first.sequence
	second.previousWindow, second.window = second.window, first.window
	for _, l := range [2]*layout{first, second} {
		if (l.sequence == eightShort) != (l.previous == eightShort) {
			clear(s.predictor.lastFactors[:]) // The bands are different.
		}
	}
	d.readBands(first)
	second.bands = first.bands
	grouping := d.readGrouping(first)
	if !r.Flag() {
		d.readBands(second)
	}
	s.lastGroups = max(first.groups, 1)
	if err := d.setLayout(first, grouping); err != nil {
		second.bands = 0
		return err
	}
	return d.setLayout(second, grouping)
}

// separate calculates the two channels of a pair.
//
// Parameters:
//   - e: the element.
func (d usacDecoder) separate(e *element[float32]) {
	s, p := e.usac, &e.usac.predictor
	switch s.stereo {
	case stereoSelected, stereoSums:
		e.separate(s.stereoBands)
	case stereoPredicted:
		length := 1024
		if d.present.config.ShortFrames {
			length = 768
		}
		first := &e.channels[0]
		p.addChannels(e, s.stereoBands)
		addImaginary(p.imaginary[:length], p.sum[:length], findImaginaryFilter(&first.layout), 1)
		if p.usesLast {
			filter := &imaginaryFilters[0][first.previousWindow]
			if first.sequence == longStop {
				filter = &imaginaryFilters[1][first.previousWindow]
			}
			addImaginary(p.imaginary[:length], p.lastSum[:length], filter, -1)
		}
		p.apply(e, s.stereoBands)
	}
}

// addChannels calculates the sum of the channels. This is the real part of the signal for the prediction.
//
// Parameters:
//   - e: the element.
//   - bands: the number of bands in each group.
func (p *stereoPredictor) addChannels(e *element[float32], bands int) {
	sign := float32(1)
	if p.isOpposite {
		sign = -1
	}
	first, second := &e.channels[0], &e.channels[1]
	first.eachBand(bands, func(i int, parts [][2]int) {
		for _, part := range parts {
			a, b := first.spectrum[part[0]:part[1]], second.spectrum[part[0]:part[1]]
			sum, last := p.sum[part[0]:part[1]], p.lastSum[part[0]:part[1]]
			// As in FFmpeg, the sum for the last frame has the coefficients of the present frame.
			for j, v := range a {
				last[j] = 0.5 * (v + float32(sign*b[j]))
			}
			if p.isUsed[i] {
				copy(sum, last)
			} else {
				copy(sum, a)
			}
		}
	})
}

// apply calculates the channels.
//
// Parameters: refer to addChannels.
func (p *stereoPredictor) apply(e *element[float32], bands int) {
	first, second := &e.channels[0], &e.channels[1]
	first.eachBand(bands, func(i int, parts [][2]int) {
		if !p.isUsed[i] {
			return
		}
		factor := p.factors[i]
		for _, part := range parts {
			a, b := first.spectrum[part[0]:part[1]], second.spectrum[part[0]:part[1]]
			imaginary := p.imaginary[part[0]:part[1]]
			for j, v := range a {
				other := b[j] - float32(factor[0]*v) - float32(factor[1]*imaginary[j])
				if p.isOpposite {
					a[j], b[j] = other+v, other-v
				} else {
					a[j], b[j] = v+other, v-other
				}
			}
		}
	})
}

// imaginaryFilters contains the filters that estimate the imaginary part. The first index is 0 for the usual sequences, 1 for
// longStart, and 2 for longStop. The second index is for the windows: two sine windows, two Kaiser-Bessel derived windows,
// a Kaiser-Bessel derived window before a sine window, and the opposite.
var imaginaryFilters = [3][4][7]float32{
	{
		{0, 0, 0.5, 0, -0.5, 0, 0},
		{0.091497, 0, 0.581427, 0, -0.581427, 0, -0.091497},
		{0.045748, 0.057238, 0.540714, 0, -0.540714, -0.057238, -0.045748},
		{0.045748, -0.057238, 0.540714, 0, -0.540714, 0.057238, -0.045748},
	},
	{
		{0.102658, 0.103791, 0.567149, 0, -0.567149, -0.103791, -0.102658},
		{0.150512, 0.047969, 0.608574, 0, -0.608574, -0.047969, -0.150512},
		{0.104763, 0.105207, 0.567861, 0, -0.567861, -0.105207, -0.104763},
		{0.148406, 0.046553, 0.607863, 0, -0.607863, -0.046553, -0.148406},
	},
	{
		{0.102658, -0.103791, 0.567149, 0, -0.567149, 0.103791, -0.102658},
		{0.150512, -0.047969, 0.608574, 0, -0.608574, 0.047969, -0.150512},
		{0.148406, -0.046553, 0.607863, 0, -0.607863, 0.046553, -0.148406},
		{0.104763, -0.105207, 0.567861, 0, -0.567861, 0.105207, -0.104763},
	},
}

// findImaginaryFilter returns the filter for the coefficients of the present frame.
//
// Parameters:
//   - l: the layout of the first channel.
func findImaginaryFilter(l *layout) *[7]float32 {
	sequence := [4]int{longStart: 1, longStop: 2}[l.sequence]
	windows := [2][2]int{{0, 2}, {3, 1}}[l.window][l.previousWindow]
	return &imaginaryFilters[sequence][windows]
}

// addImaginary adds an estimate of the imaginary part to a signal. As in FFmpeg, the signal still contains the estimate from
// the last frame with a prediction.
//
// Parameters:
//   - dst: the signal.
//   - real: the real part. It has the same length as dst.
//   - filter: the filter. It starts with the factor for the coefficient three positions after the present one.
//   - sign: the factor for the coefficients with even numbers.
func addImaginary(dst, real []float32, filter *[7]float32, sign float32) {
	// The coefficients before the start and after the end are a reflection.
	var padded [3 + 1024 + 3]float32
	last := copy(padded[3:], real) - 1
	for i := range 3 {
		padded[2-i], padded[3+last+1+i] = real[i], real[last-i]
	}
	for i := range dst {
		near := (*[7]float32)(padded[i:])
		sum := float32(filter[6]*near[0]) + float32(filter[5]*near[1]) + float32(filter[4]*near[2]) + float32(filter[3]*near[3]) +
			float32(filter[2]*near[4]) + float32(filter[1]*near[5]) + float32(filter[0]*near[6])
		if i%2 == 0 {
			sum *= sign
		}
		dst[i] += sum
	}
}
