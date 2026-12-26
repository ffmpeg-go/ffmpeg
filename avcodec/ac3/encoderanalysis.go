// Transform, coupling and strategies of the AC-3 and E-AC-3 encoders
// Copyright (c) 2000 Fabrice Bellard
// Copyright (c) 2006-2011 Justin Ruggles <justin.ruggles@gmail.com>
// Copyright (c) 2006-2010 Prakash Punnoor <prakash@punnoor.de>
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

// Ported to Go from libavcodec/ac3enc_template.c, libavcodec/ac3enc_float.c, libavcodec/ac3enc_fixed.c and libavcodec/ac3dsp.c
// in FFmpeg 9.1.

package ac3

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
)

// energy is the type of a sum of squares: float32, or int64 for the fixed-point encoder.
type energy interface{ float32 | int64 }

// analysis implements [analyzer]. T is the type of the samples and the coefficients. E is the type of their squares.
type analysis[T coefficient, E energy] struct {
	encoder   *encoder
	transform *tx.Transform[T]
	window    [blockSize]T // The first half of the window. The second half is symmetrical.
	windowed  [2 * blockSize]T
	last      [maxChannels - 1][blockSize]T // The last samples of each input channel.
	padded    [maxBlocks * blockSize]T      // Memory for a frame that is too short.

	// spectra contains the coefficients of each channel and block. For the fixed-point encoder, they are in the encoder.
	spectra [maxChannels]*[maxBlocks][blockSize]T
	limit   T // The largest coefficient.

	energies [maxBlocks][maxChannels][maxEncoderBands]E
	levels   [maxBlocks][maxChannels][maxEncoderBands]T
}

// newAnalysis makes the first stage of an encoder.
//
// Parameters:
//   - e: the encoder.
func newAnalysis[T coefficient, E energy](e *encoder) (analyzer, error) {
	a := &analysis[T, E]{encoder: e}
	var window [blockSize]float32
	audiodsp.KBDWindow(window[:], 5)
	scale, windowScale, limit := -2.0/(2*blockSize), 1.0, 1.0-1.0/(1<<24)
	if isFixed[T]() {
		scale, windowScale, limit = -1, 1<<22, 1<<24-1
	}
	a.limit = T(limit)
	for i, v := range window {
		v := float32(float64(v) * windowScale)
		if isFixed[T]() {
			v = float32(math.RoundToEven(float64(v)))
		}
		a.window[i] = T(v)
	}
	for i := range a.spectra {
		if own, isFixed := any(&e.channels[i].coefficients).(*[maxBlocks][blockSize]T); isFixed {
			a.spectra[i] = own
		} else {
			a.spectra[i] = new([maxBlocks][blockSize]T)
		}
	}
	var err error
	a.transform, err = tx.New[T](tx.MDCT, blockSize, false, scale, 0)
	return a, err
}

// analyze implements [analyzer].
func (a *analysis[T, E]) analyze(frame *avutil.Frame) {
	e := a.encoder
	size := e.blockCount * blockSize
	for i, target := range e.order() {
		var samples []T
		if frame != nil {
			samples = avutil.View[T](frame.Data[i])[:frame.Samples]
		}
		if len(samples) < size {
			clear(a.padded[copy(a.padded[:], samples):size])
			samples = a.padded[:]
		}
		a.transformChannel(&a.last[i], samples[:size], a.spectra[target+1])
	}
	if e.usesCoupling {
		if e.mode == ModeStereo {
			a.selectPhases()
		}
		a.mixCoupling()
		a.measure()
		a.selectCoordinates()
		for block := range e.blockCount {
			a.encodeCoordinates(block)
		}
	}
	if e.mode == ModeStereo {
		a.selectRematrixing()
	}
	for i := e.firstChannel(); i <= e.count; i++ {
		if spectrum, isFloat := any(a.spectra[i]).(*[maxBlocks][blockSize]float32); isFloat {
			for block := range e.blockCount {
				toFixed.Best(e.channels[i].coefficients[block][:], spectrum[block][:])
			}
		}
	}
}

// transformChannel calculates the coefficients of a channel.
//
// Parameters:
//   - last: the block before the frame. The function replaces it with the last block of the frame.
//   - samples: the samples of the frame.
//   - dst: the coefficients.
func (a *analysis[T, E]) transformChannel(last *[blockSize]T, samples []T, dst *[maxBlocks][blockSize]T) {
	previous := last[:]
	for block := 0; len(samples) > 0; block++ {
		next := samples[:blockSize]
		switch window := any(a.window[:]).(type) {
		case []float32:
			audiodsp.Window.Best(any(a.windowed[:]).([]float32), any(previous).([]float32), any(next).([]float32), window)
		case []int32:
			audiodsp.WindowInt32(any(a.windowed[:]).([]int32), any(previous).([]int32), any(next).([]int32), window)
		}
		a.transform.Real(dst[block][:], a.windowed[:], 1)
		previous, samples = next, samples[blockSize:]
	}
	*last = [blockSize]T(previous)
}

// squares returns the energy of the left channel, the right channel, their sum, and their difference.
//
// Parameters:
//   - left, right: the coefficients. The slices have the same length.
func squares[T coefficient, E energy](left, right []T) (sums [4]E) {
	right = right[:len(left)]
	for i, l := range left {
		r := right[i]
		sum, difference := l+r, l-r
		sums[0] += E(E(l) * E(l))
		sums[1] += E(E(r) * E(r))
		sums[2] += E(E(sum) * E(sum))
		sums[3] += E(E(difference) * E(difference))
	}
	return sums
}

// selectPhases selects the bands in which the coupling channel is the difference of the two channels. A band uses the
// difference only if this has much more energy than the sum in all blocks, and the band is not very quiet. The function also
// stores the energy of the two channels.
func (a *analysis[T, E]) selectPhases() {
	const quiet, margin = 1 << 14, 1 << 4 // 42 dB and 12 dB.
	e := a.encoder
	for band := range e.phases {
		e.phases[band] = true
	}
	for block := range e.blockCount {
		left, right := &a.spectra[1][block], &a.spectra[2][block]
		start := e.channels[coupling].start
		total := squares[T, E](left[:start], right[:start])
		var sums [maxEncoderBands][4]E
		for band, size := range e.couplingBands {
			s := squares[T, E](left[start:start+size], right[start:start+size])
			sums[band] = s
			a.energies[block][1][band], a.energies[block][2][band] = s[0], s[1]
			total[0] += s[0]
			total[1] += s[1]
			start += size
		}
		for band := range e.couplingBands {
			s := &sums[band]
			isLoud := max(s[0], s[1]) > max(total[0], total[1])/quiet
			e.phases[band] = e.phases[band] && isLoud && s[3]/margin > s[2]
		}
	}
	e.usesPhases = false
	for _, isDifference := range e.phases {
		e.usesPhases = e.usesPhases || isDifference
	}
}

// mixCoupling calculates the coupling channel. It is the sum of the channels with the full bandwidth, or their difference.
func (a *analysis[T, E]) mixCoupling() {
	e := a.encoder
	c := &e.channels[coupling]
	// As in FFmpeg, the function calculates some more frequencies than the channel has. They have an effect on the strategy
	// for the exponents.
	count := (c.end - c.start + 1 + 31) &^ 31
	start := min(blockSize, c.start-1+count) - count
	for block := range e.blockCount {
		dst := a.spectra[coupling][block][start : start+count]
		clear(dst)
		for i := 1; i <= e.full; i++ {
			src := a.spectra[i][block][start : start+count]
			for j, v := range src {
				dst[j] += v
			}
		}
		if e.usesPhases {
			first := c.start
			for band, size := range e.couplingBands {
				if e.phases[band] {
					left, right := a.spectra[1][block][first:first+size], a.spectra[2][block][first:first+size]
					for j, v := range left {
						a.spectra[coupling][block][first+j] = v - right[j]
					}
				}
				first += size
			}
		}
		for j, v := range dst {
			dst[j] = min(max(v, -a.limit), a.limit)
		}
	}
}

// measure calculates the energy of each channel in the coupling bands, and the levels relative to the coupling channel.
func (a *analysis[T, E]) measure() {
	e := a.encoder
	channels := e.full
	if e.mode == ModeStereo {
		channels = coupling // The function selectPhases calculated the others.
	}
	for block := range e.blockCount {
		for i := 0; i <= channels; i++ {
			start := e.channels[coupling].start
			for band, size := range e.couplingBands {
				sum := E(0)
				for _, v := range a.spectra[i][block][start : start+size] {
					sum += E(E(v) * E(v))
				}
				a.energies[block][i][band] = sum
				start += size
			}
		}
		for i := 1; i <= e.full; i++ {
			for band := range e.couplingBands {
				a.levels[block][i][band] = a.levelOf(a.energies[block][i][band], a.energies[block][coupling][band])
			}
		}
	}
}

// usualLevel is the level in the fixed-point encoder if the coupling channel is almost silent.
var usualLevel int32 = 1 << 20

// levelOf returns the level of a channel relative to the coupling channel.
//
// Parameters:
//   - channel, coupled: the energy of the two channels.
func (a *analysis[T, E]) levelOf(channel, coupled E) T {
	if !isFixed[T]() {
		level := float32(0.125)
		if coupled > 0 {
			level *= float32(math.Sqrt(float64(channel / coupled)))
		}
		return min(T(level), a.limit)
	}
	if coupled <= E(a.limit) {
		return T(usualLevel)
	}
	ratio := min(uint64(int64(channel)/(int64(coupled)>>24)), 1<<30)
	return min(T(int32(math.Sqrt(float64(ratio)))<<9), a.limit)
}

// selectCoordinates finds the blocks that get new levels, and calculates the levels for all blocks that use them.
func (a *analysis[T, E]) selectCoordinates() {
	e := a.encoder
	threshold := 0.03
	if isFixed[T]() {
		threshold = 503317
	}
	for block := range e.blockCount {
		for i := 1; i <= e.full; i++ {
			if block == 0 {
				e.blocks[block].sendsCoupling[i] = true
				continue
			}
			sum := E(0)
			for band := range e.couplingBands {
				difference := a.levels[block-1][i][band] - a.levels[block][i][band]
				sum += E(max(difference, -difference))
			}
			e.blocks[block].sendsCoupling[i] = float64(sum/E(len(e.couplingBands))) > threshold
		}
	}
	for band := range e.couplingBands {
		for block := 0; block < e.blockCount; {
			next := block + 1
			for i := 1; i <= e.full; i++ {
				coupled, channel := a.energies[block][coupling][band], a.energies[block][i][band]
				for next = block + 1; next < e.blockCount && !e.blocks[next].sendsCoupling[i]; next++ {
					coupled += a.energies[next][coupling][band]
					channel += a.energies[next][i][band]
				}
				a.levels[block][i][band] = a.levelOf(channel, coupled)
			}
			// As in FFmpeg, the last channel selects the next block for all channels.
			block = next
		}
	}
}

// encodeCoordinates converts the levels of a block to exponents and mantissas.
//
// Parameters:
//   - block: the block.
func (a *analysis[T, E]) encodeCoordinates(block int) {
	e := a.encoder
	bands := len(e.couplingBands)
	for i := 1; i <= e.full; i++ {
		if !e.blocks[block].sendsCoupling[i] {
			continue
		}
		var fixed [maxEncoderBands]int32
		switch levels := any(&a.levels[block][i]).(type) {
		case *[maxEncoderBands]float32:
			toFixed.Best(fixed[:bands], levels[:bands])
		case *[maxEncoderBands]int32:
			fixed = *levels
		}
		c := &e.blocks[block].coordinates[i]
		extractExponents.Best(c.exponents[:bands], fixed[:bands])
		smallest, largest := c.exponents[0], c.exponents[0]
		for _, exponent := range c.exponents[1:bands] {
			smallest, largest = min(smallest, exponent), max(largest, exponent)
		}
		c.common = min((max(largest, 13)-13)/3, smallest/3)
		for band := range bands {
			exponent := min(c.exponents[band]-c.common*3, 15)
			c.exponents[band] = exponent
			mantissa := fixed[band] << (5 + exponent + c.common*3) >> 24
			if exponent == 15 {
				mantissa >>= 1
			} else {
				mantissa -= 16 // The stream does not contain the first bit.
			}
			c.mantissas[band] = uint8(mantissa)
		}
	}
}

// selectRematrixing selects the bands in which the stream contains the sum and the difference of the two channels.
func (a *analysis[T, E]) selectRematrixing() {
	e := a.encoder
	end := e.channels[1].end
	for block := range e.blockCount {
		b := &e.blocks[block]
		b.sendsRematrix = block == 0
		if !e.usesRematrixing {
			continue
		}
		for band := range e.rematrixCount {
			start := int(rematrixBands[band])
			end := max(min(int(rematrixBands[band+1]), end), start)
			s := squares[T, E](a.spectra[1][block][start:end], a.spectra[2][block][start:end])
			b.rematrix[band] = min(s[2], s[3]) < min(s[0], s[1])
			if block > 0 && b.rematrix[band] != e.blocks[block-1].rematrix[band] {
				b.sendsRematrix = true
			}
		}
	}
}
