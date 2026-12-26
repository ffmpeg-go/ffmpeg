// MLP decoder
// Copyright (c) 2007-2008 Ian Caulfield
//               2009 Ramiro Polla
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

// Ported to Go from libavcodec/mlpdsp.c in FFmpeg 9.1.

package mlp

// These are the limits for the filters.
const (
	maxForward  = 8
	maxFeedback = 4
	maxUnitSize = 160 // The largest number of samples in an access unit.
)

// predictionFilter is the filter of a channel. One part uses the last samples, and the other part uses the difference between the
// samples and the prediction.
type predictionFilter struct {
	forward, feedback filterPart
}

// filterPart is one part of a predictionFilter.
type filterPart struct {
	order   int
	shift   int // The number of fractional bits of the factors. The filter uses the value of the forward part.
	factors [maxForward]int32
	history [maxForward]int32 // The last value is the first one.
}

// apply adds the prediction to the samples.
//
// Parameters:
//   - samples: the function changes them.
//   - mask: the bits of a sample that are not always zero.
func (f *predictionFilter) apply(samples []int32, mask int32) {
	// The memory is in the opposite order, thus the filter does not have to move the old values.
	var forward [maxUnitSize + maxForward]int32
	var feedback [maxUnitSize + maxForward]int32
	position := len(samples)
	copy(forward[position:], f.forward.history[:])
	copy(feedback[position:], f.feedback.history[:])
	a, b := f.forward.factors[:f.forward.order], f.feedback.factors[:f.feedback.order]
	for i, v := range samples {
		sum := int64(0)
		x := forward[position:][:len(a)]
		for j, factor := range a {
			sum += int64(x[j]) * int64(factor)
		}
		y := feedback[position:][:len(b)]
		for j, factor := range b {
			sum += int64(y[j]) * int64(factor)
		}
		sum >>= f.forward.shift
		result := int32(sum+int64(v)) & mask
		position--
		forward[position], feedback[position] = result, result-int32(sum)
		samples[i] = result
	}
	copy(f.forward.history[:], forward[:])
	copy(f.feedback.history[:], feedback[:maxFeedback])
}

// matrix calculates one channel from all channels.
type matrix struct {
	output     int
	hasLowBits bool // The stream contains the lowest bit of each sample.
	factors    [maxChannels]int32
	noiseShift int
}

// apply changes the samples of the output channel.
//
// Parameters:
//   - samples: the samples of all channels.
//   - count: the number of samples.
//   - lowBits: the lowest bit of each sample.
//   - noise: a small number for each sample, or nil.
//   - step: the first position in noise. The distance between two positions is 2*step+1.
//   - mask: the bits of a sample that are not always zero.
func (m *matrix) apply(samples *[maxChannels][maxUnitSize]int32, count int, lowBits []uint8, noise []int8, step int, mask int32) {
	var sums [maxUnitSize]int64
	accumulator := sums[:count]
	for ch, factor := range m.factors {
		if factor == 0 {
			continue
		}
		for i, v := range samples[ch][:len(accumulator)] {
			accumulator[i] += int64(v) * int64(factor)
		}
	}
	if m.noiseShift > 0 {
		index := step
		for i := range accumulator {
			index &= len(noise) - 1
			accumulator[i] += int64(noise[index]) << (m.noiseShift + 7)
			index += 2*step + 1
		}
	}
	dst := samples[m.output][:len(accumulator)]
	lowBits = lowBits[:len(accumulator)]
	for i, v := range accumulator {
		dst[i] = int32(v>>14)&mask + int32(lowBits[i])
	}
}
