// Dolby E decoder
// Copyright (C) 2017 foo86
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

// Ported to Go from libavcodec/dolby_e.c in FFmpeg 9.1.

package dolbye

var (
	timeCodes      = [6]int{1: 0, 2: 0, 3: 0, 4: 1, 5: 1} // The index for the time constants, for each frame rate code.
	thresholdCodes = [6]int{1: 0, 2: 0, 3: 1, 4: 2, 5: 2} // The index in hearingThresholds, for each frame rate code.

	slowDecays     = [2][2]int32{{27, 65535}, {32, 21}}
	backwardDecays = [3][2][2]int32{{{354, 65535}, {425, 425}}, {{266, 65535}, {320, 65535}}, {{213, 65535}, {256, 65535}}}
	gainOffsets    = [3][4]int{{12, 8, 4, 0}, {14, 10, 6, 0}, {12, 8, 4, 0}}
	backwardLimits = [3]int{9, 17, 24} // The lowest exponents that the backward masking has an effect on.
)

// maskParameters are the values in the packet that select the masking curves.
type maskParameters struct {
	gainPosition int // The position in the table of corrections for the fast curve.
	fastGain     int // The distance of the fast curve.
	mode         int // The index for the slow curve.
}

// addLevels adds two levels, which have a logarithmic scale.
//
// Parameters:
//   - a, b: the levels.
func addLevels(a, b int32) int32 {
	difference := max(a-b, b-a) >> 1
	return max(a, b) + logSums[min(int(difference), len(logSums)-1)]
}

// allocate calculates the bit-allocation codes from the exponents. The method is similar to the one of AC-3: the exponents and
// the masking curves give the level of the noise that a person can hear.
//
// Parameters:
//   - rateCode: the code of the frame rate.
//   - p: the parameters of the masking curves.
//   - offset: the offset of the noise level.
func (b *block) allocate(rateCode int, p maskParameters, offset int) {
	size, time := b.size, timeCodes[rateCode]
	var levels, mask [maxExponents]int32
	exponents := b.exponents[:b.count]
	for i, exponent := range exponents {
		levels[i] = (48 - int32(exponent)) * 64
	}
	fastGain := int32(p.fastGain+1) * 128
	fastDecay, slowGain := fastDecays[size][time][p.mode], slowGains[size][p.mode]
	corrections := fastGainChanges[size][time][gainOffsets[size][p.gainPosition]:]
	fast, slow := int32(0), int32(0)
	for i := range exponents {
		fast = addLevels(fast-fastDecay[i], levels[i]-fastGain+corrections[i])
		slow = addLevels(slow-slowDecays[time][p.mode], levels[i]-slowGain[i])
		mask[i] = max(fast, slow)
	}
	fast = 0
	for i := len(exponents) - 1; i > backwardLimits[size]; i-- {
		fast = addLevels(fast-backwardDecays[size][time][p.mode], levels[i]-fastGain)
		mask[i] = max(mask[i], fast)
	}
	threshold := hearingThresholds[size][thresholdCodes[rateCode]]
	for i := range exponents {
		mask[i] = max(mask[i], threshold[i])
	}
	if size == 0 {
		compensate(&mask)
	}
	for i := range exponents {
		code := (int32(16*(offset-64)) + levels[i] - mask[i]) >> 5
		b.allocation[i] = allocationCodes[min(max(code, 0), 63)]
	}
}

// compensate decreases the mask around strong low frequencies. A short block does not separate these frequencies well.
//
// Parameters:
//   - mask: the mask.
func compensate(mask *[maxExponents]int32) {
	var changes [16 + 1]int32
	for i, gains := range lowGains {
		strongest, highest, sum := 0, int32(-1<<31), int32(0)
		first := max(i-3, 0)
		for j := first; j <= i+3; j++ {
			v := mask[j] + gains[j-first]
			if v > highest {
				strongest, highest = j, v
			}
			sum = addLevels(sum, v)
		}
		if mask[i] < sum {
			for j, change := range lowChanges {
				if position := strongest - 3 + j; position >= 0 {
					changes[position] += change
				}
			}
		}
	}
	for i, change := range changes[:16] {
		mask[i] = max(mask[i]+max(change, -512), 0)
	}
}
