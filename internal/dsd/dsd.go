// DSD to PCM conversion
// Copyright (c) 2009, 2011 Sebastian Gesemann. All rights reserved.
// Copyright (c) 2014 Peter Ross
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

// Ported to Go from libswresample/dsd2pcm.c in FFmpeg 9.1.

// Package dsd converts Direct Stream Digital audio, which has one bit for each sample, to PCM.
//
// A low-pass filter with 96 factors makes one PCM sample from each group of 8 bits. Thus the sample rate of the result is the
// number of bytes for each second.
package dsd

import "math/bits"

// tables is the number of tables. Each one contains the effect of 8 bits on one half of the filter.
const tables = 6

// memory is the number of old bytes that the filter uses.
const memory = 2*tables - 1

// Silence is a byte that gives silence.
const Silence = 0x69

// halfFilter is the second half of the filter. The first half is the same in the opposite order.
var halfFilter = [8 * tables]float64{
	0.09950731974056658, 0.09562845727714668, 0.08819647126516944,
	0.07782552527068175, 0.06534876523171299, 0.05172629311427257,
	0.0379429484910187, 0.02490921351762261, 0.0133774746265897,
	0.003883043418804416, -0.003284703416210726, -0.008080250212687497,
	-0.01067241812471033, -0.01139427235000863, -0.0106813877974587,
	-0.009007905078766049, -0.006828859761015335, -0.004535184322001496,
	-0.002425035959059578, -0.0006922187080790708, 0.0005700762133516592,
	0.001353838005269448, 0.001713709169690937, 0.001742046839472948,
	0.001545601648013235, 0.001226696225277855, 0.0008704322683580222,
	0.0005381636200535649, 0.000266446345425276, 7.002968738383528e-05,
	-5.279407053811266e-05, -0.0001140625650874684, -0.0001304796361231895,
	-0.0001189970287491285, -9.396247155265073e-05, -6.577634378272832e-05,
	-4.07492895872535e-05, -2.17407957554587e-05, -9.163058931391722e-06,
	-2.017460145032201e-06, 1.249721855219005e-06, 2.166655190537392e-06,
	1.930520892991082e-06, 1.319400334374195e-06, 7.410039764949091e-07,
	3.423230509967409e-07, 1.244182214744588e-07, 3.130441005359396e-08,
}

// forward and backward contain the sum of the factors for each value of a byte. The table backward is for the bytes in the first
// half of the filter, whose bits have the opposite order.
var forward, backward [tables][256]float64

func init() {
	for t := range tables {
		for value := range 256 {
			sum := 0.0
			for m, factor := range halfFilter[(tables-1-t)*8:][:8] {
				if value>>(7-m)&1 == 0 {
					factor = -factor
				}
				sum += factor
			}
			forward[t][value], backward[t][bits.Reverse8(uint8(value))] = sum, sum
		}
	}
}

// Converter converts one channel. It keeps the last bytes for the next call.
type Converter struct {
	data    []byte // The old bytes, and then the bytes of the present call.
	started bool
}

// Reset removes the effect of the old bytes.
func (c *Converter) Reset() { c.started = false }

// Convert makes samples from bytes. The first bit of a byte is the most significant one.
//
// Parameters:
//   - dst: the function fills it. It has one sample for each byte.
//   - src: the bytes.
func (c *Converter) Convert(dst []float32, src []byte) {
	if !c.started {
		// The first half starts with the bits in the opposite order. FFmpeg does the same.
		c.data = c.data[:0]
		for i := range memory {
			b := byte(Silence)
			if i < tables-1 {
				b = bits.Reverse8(Silence)
			}
			c.data = append(c.data, b)
		}
		c.started = true
	}
	c.data = append(c.data[:memory], src...)
	for i := range src {
		w := c.data[i:][:memory+1]
		sum := 0.0
		for t := range tables {
			sum += forward[t][w[memory-t]] + backward[t][w[t]]
		}
		dst[i] = float32(sum)
	}
	copy(c.data, c.data[len(src):])
}
