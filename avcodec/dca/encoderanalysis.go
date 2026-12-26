// Copyright (C) 2008-2012 Alexander E. Patrakov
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

// Ported to Go from libavcodec/dcaenc.c in FFmpeg 9.1.

package dca

import (
	"math"
	"math/bits"
	"slices"
	"sync"

	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// The encoder uses levels in centibels: 100 units are a factor of 10 in power. The level of the largest sample is zero.
const (
	silence   = -2047 // The lowest level.
	levelStep = -0.005
)

// encoderTables contains the tables that do not depend on the parameters of an encoder.
type encoderTables struct {
	cosines   [2048]int32                       // One period of a cosine, with 31 bits after the point.
	subbands  [coreSubbands][coreSubbands]int32 // The cosines for the transform to subbands.
	levels    [2048]int32                       // The amplitude for each level from zero to silence.
	starts    [33]uint16                        // The first possible index in levels for each number of bits in an amplitude.
	additions levelSums
	window    [512]int32 // The window for the split into subbands.
	low       [512]int32 // The window for the low-frequency channel.
	response  [8]int32   // The level of a subband at the frequencies near its edge.
}

// encoderTable returns the tables.
var encoderTable = sync.OnceValue(func() *encoderTables {
	t := new(encoderTables)
	t.cosines[0], t.cosines[1024] = math.MaxInt32, -math.MaxInt32
	for i := 1; i < 512; i++ {
		v := int32(math.MaxInt32 * libm.Cos(math.Pi*float64(i)/1024))
		t.cosines[i], t.cosines[1024-i], t.cosines[1024+i], t.cosines[2048-i] = v, -v, -v, v
	}
	for band := range t.subbands {
		for i := range t.subbands[band] {
			t.subbands[band][i] = t.cosines[(2*band+1)*(2*i+65)<<3&2047]
		}
	}
	for i := range t.levels {
		t.levels[i] = int32(math.MaxInt32 * math.Pow(10, levelStep*float64(i)))
	}
	for i := range t.starts {
		t.starts[i] = uint16(t.search(int32(min(int64(1)<<i-1, math.MaxInt32)), 0, 1024))
	}
	t.additions = newLevelSums()
	for i, v := range usualWindow {
		t.window[i] = int32(v * (1 << 36))
	}
	for k := range 32 {
		for j := range 8 {
			v := int32(0xffffff800000 * float64(lowWindow64[8*k+j]))
			t.low[64*j+k], t.low[64*(7-j)+63-k] = v, v
		}
	}
	for j := range t.response {
		sum := 0.0
		for i, v := range usualWindow {
			if i&64 != 0 {
				v = -v
			}
			sum += float64(float64(v) * libm.Cos(2*math.Pi*(float64(i)+0.5-256)*(float64(j)+0.5)/512))
		}
		t.response[j] = int32(200 * math.Log10(sum))
	}
	return t
})

// level returns the level of an amplitude.
//
// Parameters:
//   - v: the amplitude, with a sign.
func (t *encoderTables) level(v int32) int32 {
	v = max(v, -v)
	return -t.search(v, int32(t.starts[bits.Len32(uint32(v))]), 32) // One bit is a factor of 60 levels.
}

// search returns the last index in levels whose value is not less than an amplitude.
//
// Parameters:
//   - v: the amplitude.
//   - found: an index that is not after the result.
//   - step: a power of 2. The distance to the result must be less than 2*step.
func (t *encoderTables) search(v, found, step int32) int32 {
	for ; step > 0; step >>= 1 {
		if next := found + step; next < int32(len(t.levels)) && t.levels[next] >= v {
			found = next
		}
	}
	return found
}

// peak returns the level of the largest sample.
//
// Parameters:
//   - samples: the samples.
func (t *encoderTables) peak(samples []int32) int32 {
	largest := int32(0)
	for _, v := range samples {
		largest = max(largest, v, -v)
	}
	return t.level(largest)
}

// split calculates the samples of the subbands.
func (c *encoderChannel) split() {
	t := encoderTable()
	for i := range encoderBlocks {
		var sums [64]int32
		foldWindow.Best(&sums, (*[512]int32)(c.signal[i*coreSubbands:]), &t.window)
		var folded [coreSubbands]int32
		for k := range 16 {
			folded[k] = sums[16+k] - sums[15-k]
			folded[16+k] = sums[32+k] + sums[63-k]
		}
		for band := range c.subbands {
			sum := sumProducts.Best(&folded, &t.subbands[band])
			if (band+1)&2 != 0 {
				sum = -sum
			}
			c.subbands[band].samples[historySize+i] = sum
		}
	}
}

// reduce calculates the samples of the low-frequency channel with the low sample rate.
func (l *lowChannel) reduce() {
	t := encoderTable()
	for i := range l.samples {
		sum := int32(0)
		for j, v := range l.signal[i*lowRatio:][:len(t.low)] {
			sum += multiply(v, t.low[j], 32)
		}
		l.samples[i] = sum
	}
}

// These are the dimensions of the model of the ear.
const (
	earBands       = 25  // The number of filters in the ear.
	earFrequencies = 256 // The number of frequencies.
)

// earModel calculates the noise that a person cannot hear because of the signal.
type earModel struct {
	// The level of each frequency after each filter. The two tables have the same contents in a different order.
	byBand      [earBands][earFrequencies]int16
	byFrequency [earFrequencies][earBands + 7]int16 // The last values are only for the vector code.
	transform   *tx.Transform[int32]
}

// newEarModel makes a model.
//
// Parameters:
//   - sampleRate: the sample rate.
func newEarModel(sampleRate int) *earModel {
	m := new(earModel)
	for band := range earBands {
		for i := range earFrequencies {
			frequency := float64(sampleRate) * (float64(i) + 0.5) / (2 * earFrequencies)
			level := int16(int32(10 * (hearing(frequency) + earFilter(band, frequency))))
			m.byBand[band][i], m.byFrequency[i][band] = level, level
		}
	}
	m.transform, _ = tx.New[int32](tx.MDCT, earFrequencies, false, 1, 0) // The length is always possible.
	return m
}

// hearing returns the sensitivity of the outer and the middle ear in dB.
//
// Parameters:
//   - frequency: the frequency in Hz.
func hearing(frequency float64) float64 {
	f := frequency / 1000
	return float64(-3.64*math.Pow(f, -0.8)) + float64(6.8*math.Exp(-0.6*(f-3.4)*(f-3.4))) -
		float64(6.0*math.Exp(-0.15*(f-8.7)*(f-8.7))) - float64(0.0006*(f*f)*(f*f))
}

// earFilter returns the response of a filter in the inner ear in dB.
//
// Parameters:
//   - band: the filter.
//   - frequency: the frequency in Hz.
func earFilter(band int, frequency float64) float64 {
	h := (frequency - earCenters[band]) / earWidths[band]
	h = 1 + float64(h*h)
	return 20 * math.Log10(1/(h*h))
}

// addNoise adds the noise that the signal of one channel permits.
//
// Parameters:
//   - curve: the level of the noise at each frequency. The function changes it.
//   - signal: the samples.
func (m *earModel) addNoise(curve *[earFrequencies]int16, signal *[2 * earFrequencies]int32) {
	// These numbers set the threshold in quiet and the level of the noise relative to the signal.
	const threshold, ratio = -1114, 928
	t := encoderTable()
	var data [2 * earFrequencies]int32
	for i, v := range signal {
		data[i] = round(int64(multiply(v, math.MaxInt32>>1-t.cosines[(4*i+2)&2047]>>1, 32)), 4)
	}
	var spectrum [earFrequencies]int32
	m.transform.Real(spectrum[:], data[:], 1)

	var energies [earBands + 7]int16 // The energy after each filter.
	for i := range energies {
		energies[i] = threshold
	}
	for i, v := range spectrum {
		addLevels.Best(energies[:], m.byFrequency[i][:], int16(t.level(v))+t.additions.increase[0], &t.additions)
	}
	var sensitivity [earFrequencies]int16
	for i := range sensitivity {
		sensitivity[i] = silence
	}
	for band, energy := range energies[:earBands] {
		addLevels.Best(sensitivity[:], m.byBand[band][:], -energy, &t.additions)
	}
	for i, v := range sensitivity {
		sensitivity[i] = -v - threshold - ratio
	}
	addLevels.Best(curve[:], sensitivity[:], 0, &t.additions)
}

// calculateMasking calculates the level of the noise that a person cannot hear in each subband.
func (e *encoder) calculateMasking() {
	var smallest [earFrequencies]int32
	for i := range smallest {
		smallest[i] = 2048
	}
	for part := range subframeParts {
		var curve [earFrequencies]int16
		for i := range curve {
			curve[i] = silence
		}
		for i := range e.channels {
			start := encoderHistory/4 + part*encoderSamples/subframeParts
			e.ear.addNoise(&curve, (*[2 * earFrequencies]int32)(e.channels[i].signal[start:]))
		}
		for i, v := range curve {
			smallest[i] = min(smallest[i], int32(v))
		}
	}

	// A subband has 8 frequencies of its own, and it also contains a part of the 4 nearest frequencies on each side.
	const own = earFrequencies / coreSubbands
	response := &encoderTable().response
	for band := range e.masking {
		level := int32(2048)
		for i := range own {
			if low := band*own - own/2 + i; band > 0 {
				level = min(level, smallest[low]-response[own-1-i])
			}
			if high := band*own + own/2 + i; band < coreSubbands-1 {
				level = min(level, smallest[high]-response[i])
			}
		}
		// There is no other subband at the two ends.
		if band == 0 {
			level = min(level, slices.Min(smallest[:own/2]))
		}
		if band == coreSubbands-1 {
			level = min(level, slices.Min(smallest[earFrequencies-own/2:]))
		}
		e.masking[band] = level
	}
}
