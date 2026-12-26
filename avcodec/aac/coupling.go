// Channel coupling of AAC
// Copyright (c) 2005-2006 Oded Shimon ( ods15 ods15 dyndns org )
// Copyright (c) 2006-2007 Maxim Gavrilov ( maxim.gavrilov gmail com )
// Copyright (c) 2008-2013 Alex Converse <alex.converse@gmail.com>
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

// Ported to Go from libavcodec/aac/aacdec.c, libavcodec/aac/aacdec_proc_template.c,
// libavcodec/aac/aacdec_float_coupling.h and libavcodec/aac/aacdec_fixed_coupling.h in FFmpeg 9.1.

package aac

import (
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec/mpeg4audio"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
)

// couplingPoint tells when the decoder adds a coupling channel to its targets.
type couplingPoint uint8

const (
	beforeShaping   couplingPoint = 0
	beforeTransform couplingPoint = 1
	afterTransform  couplingPoint = 3
)

// coupling describes a coupling channel, which the decoder adds to other channels.
type coupling[T number] struct {
	point       couplingPoint
	targetCount int
	targets     [8]struct {
		kind elementType
		id   int
		// channels tells which channels of a pair are the target. Bit 1 is for the first channel, and bit 0 is for the second
		// channel. If it is zero, both channels have the same gains.
		channels int
	}
	gains [16][maxTypes]T
}

// couplingScales contains the steps of the gains.
var couplingScales = [4]float32{1.09050773266525765921, 1.18920711500272106672, math.Sqrt2, 2}

// couplingPowers contains 2^(i/8) with 30 bits after the point.
var couplingPowers = [8]int32{1 << 30, 1170923762, 1276901417, 1392470869, 1518500250, 1655936265, 1805811301, 1969251188}

// fixedCouplingOffset is the fixed-point number for the gain 1. The numbers around it are the exponents of 2^(1/8).
const fixedCouplingOffset = 1024

// couplingGain calculates a gain.
//
// Parameters:
//   - scale: the number of the step.
//   - v: the exponent.
//   - isNegative: true for a gain that changes the sign.
func couplingGain[T number](scale, v int, isNegative bool) (T, error) {
	if !isFixed[T]() {
		gain := float32(math.Pow(float64(couplingScales[scale]), float64(-v)))
		if isNegative {
			gain = -gain
		}
		return T(gain), nil
	}
	gain := fixedCouplingOffset - v<<scale
	if isNegative {
		gain -= 2 * fixedCouplingOffset // As in FFmpeg, the exponent does not change its sign.
	}
	if (max(gain, -gain)-fixedCouplingOffset)>>3 > 30 {
		return 0, fmt.Errorf("the gain of a coupling channel is too large: %w", avutil.ErrInvalidData)
	}
	return T(gain), nil
}

// readCoupling reads a coupling channel.
//
// Parameters:
//   - e: the element.
func (d *decoder[T]) readCoupling(e *element[T]) error {
	r, u, c := &d.bits, &e.coupling, &e.channels[0]
	u.point = couplingPoint(2 * r.Bit())
	u.targetCount = int(r.Bits(3)) + 1
	lists := 0
	for i := range u.targets[:u.targetCount] {
		t := &u.targets[i]
		t.kind, t.channels = singleElement, 2
		isPair := r.Flag()
		t.id = int(r.Bits(4))
		if isPair {
			t.kind, t.channels = pairElement, int(r.Bits(2))
		}
		if lists++; t.channels == 3 {
			lists++
		}
	}
	if r.Flag() || u.point != beforeShaping {
		u.point++
	}
	hasSign, scale := r.Flag(), int(r.Bits(2))
	if err := d.readChannel(c, false); err != nil {
		return err
	}

	one, _ := couplingGain[T](0, 0, false)
	for list := range lists {
		isCommon, exponent, gain := true, 0, one
		if list > 0 {
			isCommon = u.point == afterTransform || r.Flag()
			if isCommon {
				exponent = int(r.VLC(scaleBook)) - scaleZero
			}
			var err error
			if gain, err = couplingGain[T](scale, exponent, false); err != nil {
				return err
			}
		}
		if u.point == afterTransform {
			u.gains[list][0] = gain
			continue
		}
		for i := range c.groups * c.bands {
			if c.types[i] == bandZero {
				continue
			}
			if !isCommon {
				if difference := int(r.VLC(scaleBook)) - scaleZero; difference != 0 {
					exponent += difference
					v, isNegative := exponent, false
					if hasSign {
						v, isNegative = exponent>>1, exponent&1 != 0
					}
					var err error
					if gain, err = couplingGain[T](scale, v, isNegative); err != nil {
						return err
					}
				}
			}
			u.gains[list][i] = gain
		}
	}
	return nil
}

// couple adds the coupling channels to an element.
//
// Parameters:
//   - e: the element.
//   - kind, id: the type and the number of the element.
//   - point: only use the coupling channels for this point.
func (d *decoder[T]) couple(e *element[T], kind elementType, id int, point couplingPoint) {
	for _, source := range d.elements[couplingElement] {
		if source == nil || source.coupling.point != point {
			continue
		}
		list := 0
		for i := range source.coupling.targets[:source.coupling.targetCount] {
			t := &source.coupling.targets[i]
			if t.kind != kind || t.id != id {
				if list++; t.channels == 3 {
					list++
				}
				continue
			}
			if t.channels != 1 {
				d.addCoupling(&e.channels[0], source, list)
				if t.channels != 0 {
					list++
				}
			}
			if t.channels != 2 {
				d.addCoupling(&e.channels[1], source, list)
				list++
			}
		}
	}
}

// addCoupling adds a coupling channel to one channel.
//
// Parameters:
//   - target: the channel.
//   - source: the coupling channel.
//   - list: the number of the list of gains.
func (d *decoder[T]) addCoupling(target *channel[T], source *element[T], list int) {
	c, gains := &source.channels[0], &source.coupling.gains[list]
	if source.coupling.point == afterTransform {
		n := 1024
		if d.present.config.SBR == mpeg4audio.Present {
			n = 2048
		}
		addScaled(target.output[:n], c.output[:n], gains[0])
		return
	}
	if d.present.config.Object == mpeg4audio.AACLTP {
		return // FFmpeg does not support this.
	}
	start := 0
	for g := range c.groups {
		for band := range c.bands {
			i := g*c.bands + band
			if c.types[i] == bandZero {
				continue
			}
			low, high := start+int(c.starts[band]), start+int(c.starts[band+1])
			for range c.groupLengths[g] {
				addScaled(target.spectrum[low:high], c.spectrum[low:high], gains[i])
				low, high = low+shortStride, high+shortStride
			}
		}
		start += int(c.groupLengths[g]) * shortStride
	}
}

// addScaled multiplies numbers by the gain of a coupling channel and adds them to other numbers.
//
// Parameters:
//   - dst: the numbers to change.
//   - src: the numbers to add. It has the same length as dst.
//   - gain: the gain.
func addScaled[T number](dst, src []T, gain T) {
	switch dst := any(dst).(type) {
	case []float32:
		audiodsp.MulAdd.Best(dst, any(src).([]float32), float32(gain))
	case []int32:
		addScaledFixed(dst, any(src).([]int32), int32(gain))
	}
}

// addScaledFixed is addScaled for fixed-point numbers.
//
// Parameters: refer to addScaled.
func addScaledFixed(dst, src []int32, gain int32) {
	sign := int64(1)
	if gain < 0 {
		sign, gain = -1, -gain
	}
	factor, shift := sign*int64(couplingPowers[gain&7]), (gain-fixedCouplingOffset)>>3
	if shift < -31 {
		return
	}
	for i, v := range src[:len(dst)] {
		term := int32((int64(v)*factor + 1<<36) >> 37)
		if shift < 0 {
			dst[i] += int32((int64(term) + 1<<(-shift-1)) >> -shift)
		} else {
			dst[i] += term << shift
		}
	}
}
