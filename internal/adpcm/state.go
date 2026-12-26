// ADPCM codecs
// Copyright (c) 2001-2003 The FFmpeg project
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

// Ported to Go from libavcodec/adpcm.c, libavcodec/adpcm.h and libavcodec/adpcm_data.c in FFmpeg 9.1.

// Package adpcm contains the parts that the ADPCM codecs have in common.
//
// An ADPCM codec stores the difference between each sample and a prediction, usually as 4 bits. The size of the steps
// changes with the signal. Most codecs are a combination of three parts: the header of a packet, the order of the codes, and
// the function that converts one code to a sample. Thus a codec is a [Format] that connects these parts.
package adpcm

import "math"

// State is the state of one channel. A codec uses only some of the fields.
type State struct {
	Predictor int // The last sample, or the prediction for the next one.
	Index     int // The position in a table of steps.
	Step      int // The size of a step.

	Sample1, Sample2 int // The last sample and the one before it.
	Coeff1, Coeff2   int // The factors for these samples.
}

// An Expander converts a code to a sample and changes the state of the channel.
type Expander func(s *State, code int) int16

// Clip16 limits a number to the range of a 16-bit sample.
//
// Parameters:
//   - v: the number.
func Clip16(v int) int { return min(max(v, math.MinInt16), math.MaxInt16) }

// SignExtend converts the low bits of a number to a signed number.
//
// Parameters:
//   - v: the number.
//   - bits: the number of bits.
func SignExtend(v, bits int) int { return v << (64 - bits) >> (64 - bits) }

// LastIndex is the highest position in the table of steps.
const LastIndex = len(Steps) - 1

// Steps is the table of steps of the IMA codecs.
var Steps = [89]int16{
	7, 8, 9, 10, 11, 12, 13, 14, 16, 17,
	19, 21, 23, 25, 28, 31, 34, 37, 41, 45,
	50, 55, 60, 66, 73, 80, 88, 97, 107, 118,
	130, 143, 157, 173, 190, 209, 230, 253, 279, 307,
	337, 371, 408, 449, 494, 544, 598, 658, 724, 796,
	876, 963, 1060, 1166, 1282, 1411, 1552, 1707, 1878, 2066,
	2272, 2499, 2749, 3024, 3327, 3660, 4026, 4428, 4871, 5358,
	5894, 6484, 7132, 7845, 8630, 9493, 10442, 11487, 12635, 13899,
	15289, 16818, 18500, 20350, 22385, 24623, 27086, 29794, 32767,
}

// IndexChanges gives the change of [State.Index] for each code of the IMA codecs.
var IndexChanges = [16]int8{-1, -1, -1, -1, 2, 4, 6, 8, -1, -1, -1, -1, 2, 4, 6, 8}

// These tables are for the Yamaha codecs. The encoders for the IMA codecs also use the second one.
var (
	YamahaScales      = [16]int16{230, 230, 230, 230, 307, 409, 512, 614, 230, 230, 230, 230, 307, 409, 512, 614}
	YamahaDifferences = [16]int8{1, 3, 5, 7, 9, 11, 13, 15, -1, -3, -5, -7, -9, -11, -13, -15}
)

// These tables are for the Microsoft codec.
var (
	Adaptation  = [16]int16{230, 230, 230, 230, 307, 409, 512, 614, 768, 614, 512, 409, 307, 230, 230, 230}
	AdaptCoeff1 = [7]int{64, 128, 0, 48, 60, 115, 98}
	AdaptCoeff2 = [7]int{0, -64, 0, 16, 0, -52, -58}
)

// XACoefficients gives the factors for the last two samples in the codecs for CD-ROM XA and PlayStation.
var XACoefficients = [5][2]int{{0, 0}, {60, 0}, {115, -52}, {98, -55}, {122, -60}}

// move changes the state of an IMA codec by a difference. It returns the new sample.
//
// Parameters:
//   - difference: the difference without its sign.
//   - code: the code of 4 bits. The highest bit is the sign.
func (s *State) move(difference, code int) int16 {
	if code&8 != 0 {
		difference = -difference
	}
	s.Predictor = Clip16(s.Predictor + difference)
	s.Index = min(max(s.Index+int(IndexChanges[code&15]), 0), LastIndex)
	return int16(s.Predictor)
}

// ExpandQT is the [Expander] of the reference IMA codec. It rounds each part of the difference.
func ExpandQT(s *State, code int) int16 {
	step := int(Steps[s.Index])
	difference := step >> 3
	if code&4 != 0 {
		difference += step
	}
	if code&2 != 0 {
		difference += step >> 1
	}
	if code&1 != 0 {
		difference += step >> 2
	}
	return s.move(difference, code)
}

// ExpandIMA is the [Expander] of the IMA codecs that round the difference one time.
func ExpandIMA(s *State, code int) int16 { return s.move((2*(code&7)+1)*int(Steps[s.Index])>>3, code) }

// ExpandIMA4 is [ExpandIMA] with half of the difference.
func ExpandIMA4(s *State, code int) int16 { return s.move((2*(code&7)+1)*int(Steps[s.Index])>>4, code) }

// ExpandIMA6 is [ExpandIMA] with an eighth part of the difference.
func ExpandIMA6(s *State, code int) int16 { return s.move((2*(code&7)+1)*int(Steps[s.Index])>>6, code) }

// ExpandWhole is the [Expander] of the IMA codecs that do not add half of a step.
func ExpandWhole(s *State, code int) int16 { return s.move((code&7)*int(Steps[s.Index])>>2, code) }

// ExpandArgo converts a code of the Argonaut Games codec to a sample.
//
// Parameters:
//   - s: the state of the channel.
//   - code: the code of 4 bits.
//   - shift: the number of bits to move the code.
//   - second: true to use also the sample before the last one for the prediction.
func ExpandArgo(s *State, code, shift int, second bool) int16 {
	sample := SignExtend(code, 4) << shift
	if second {
		sample += 8*s.Sample1 - 4*s.Sample2
	} else {
		sample += 4 * s.Sample1
	}
	sample = Clip16(sample >> 2)
	s.Sample2, s.Sample1 = s.Sample1, sample
	return int16(sample)
}

// ExpandPlayStation reads the samples of one block of a PlayStation codec. The block starts with the factors and the size of
// the steps.
//
// Parameters:
//   - in: the packet.
//   - s: the state of the channel.
//   - out: the memory for the samples.
//   - hasFlags: true if a byte with flags follows the first byte.
func ExpandPlayStation(in *Reader, s *State, out []int16, hasFlags bool) error {
	first := in.Byte()
	filter, shift := first>>4, first&15
	if filter >= len(XACoefficients) {
		return errFilter
	}
	const silence = 7
	muted := hasFlags && in.Byte()&7 == silence
	factors := XACoefficients[filter]
	code := 0
	for n := range out {
		if code >>= 4; n&1 == 0 {
			code = in.Byte()
		}
		sample := 0
		if !muted {
			sample = SignExtend(code, 4)<<12>>shift + (s.Sample1*factors[0]+s.Sample2*factors[1])/64
		}
		out[n] = int16(Clip16(sample))
		s.Sample2, s.Sample1 = s.Sample1, sample
	}
	return nil
}
