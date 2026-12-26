// Output of the AC-3 decoder
// Copyright (c) 2006 Kartikey Mahendra BHATT (bhattkm at gmail dot com)
// Copyright (c) 2007 Justin Ruggles <justin.ruggles@gmail.com>
// Copyright (c) 2011 Justin Ruggles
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

// Ported to Go from libavcodec/ac3dec.c, libavcodec/ac3dec_fixed.c and libavcodec/ac3dsp.c in FFmpeg 9.1.

package ac3

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
)

// setMatrix calculates the levels of the channels for a mix to stereo or mono.
func (d *decoder[T, O]) setMatrix() {
	mode, count := d.header.Mode, int(fullChannels[d.header.Mode])
	center, surround := gainLevels[d.header.Mix.Center], gainLevels[d.header.Mix.Surround]
	var levels [2][maxChannels]float32
	for i, level := range stereoLevels[mode][:count] {
		levels[0][i], levels[1][i] = gainLevels[level[0]], gainLevels[level[1]]
	}
	if mode > ModeMono && mode&1 != 0 {
		levels[0][1], levels[1][1] = center, center
	}
	switch mode {
	case Mode2F1R, Mode3F1R:
		level := float32(float64(surround) * (math.Sqrt2 / 2))
		levels[0][mode-2], levels[1][mode-2] = level, level
	case Mode2F2R, Mode3F2R:
		levels[0][mode-4], levels[1][mode-3] = surround, surround
	}
	for i := range levels {
		sum := float32(0)
		for _, level := range levels[i][:count] {
			sum += level
		}
		for j := range levels[i][:count] {
			levels[i][j] *= 1 / sum
		}
	}
	for i := range count {
		if d.outputMode == ModeMono {
			levels[0][i] = float32(float64(levels[0][i]+levels[1][i]) * (math.Sqrt2 / 2))
		}
		for j := range levels {
			if isFixed[T]() {
				d.matrix[j][i] = O(int16(float64(levels[j][i]*4096) + 0.5))
			} else {
				d.matrix[j][i] = O(levels[j][i])
			}
		}
	}
}

// transform converts the coefficients to samples.
//
// Parameters:
//   - base: refer to firstBuffer.
func (d *decoder[T, O]) transform(base int) {
	full := int(fullChannels[d.header.Mode])
	isDifferent := false
	for i := 2; i <= full; i++ {
		isDifferent = isDifferent || d.channels[i].isShort != d.channels[1].isShort
	}
	if isDifferent {
		// It is not possible to mix the coefficients of transforms with different lengths. Thus the decoder mixes the
		// samples.
		if d.isMixed {
			d.isMixed = false
			d.separateOverlap()
		}
		d.transformChannels(d.header.Channels, base)
		if d.mixes() {
			var samples [maxChannels][]O
			for i := range full {
				samples[i] = d.targets[i][:blockSize]
			}
			mix(samples[:full], &d.matrix, d.outputChannels, &d.sums)
		}
		return
	}
	if d.mixes() {
		var spectra, overlap [maxChannels][]T
		for i := range full {
			spectra[i], overlap[i] = d.channels[i+1].spectrum[:], d.overlap[i][:blockSize/2]
		}
		mix(spectra[:full], &d.matrix, d.outputChannels, &d.sums)
		if !d.isMixed {
			d.isMixed = true
			mix(overlap[:full], &d.matrix, d.outputChannels, &d.sums)
		}
	}
	d.transformChannels(d.outputChannels, base)
}

// transformChannels calculates the inverse transform and adds the end of the last block.
//
// Parameters:
//   - count: the number of channels.
//   - base: refer to firstBuffer.
func (d *decoder[T, O]) transformChannels(count, base int) {
	const half = blockSize / 2
	for i := range count {
		c, target, overlap := &d.channels[i+1], d.targets[i][:blockSize], &d.overlap[base+i]
		if !c.isShort {
			d.long.Real(d.scratch[:], c.spectrum[:], 1)
			d.join(target, overlap)
			copy(overlap[:half], d.scratch[half:])
			continue
		}
		part := d.scratch[half:]
		for j := range part {
			part[j] = c.spectrum[2*j]
		}
		d.short.Real(d.scratch[:half], part, 1)
		d.join(target, overlap)
		for j := range part {
			part[j] = c.spectrum[2*j+1]
		}
		d.short.Real(overlap[:half], part, 1)
	}
}

// join makes the output of a block from the end of the last block and the start of the scratch buffer.
//
// Parameters:
//   - dst: the output.
//   - overlap: the end of the last block.
func (d *decoder[T, O]) join(dst []O, overlap *[blockSize]T) {
	const half = blockSize / 2
	switch dst := any(dst).(type) {
	case []float32:
		last, next, window := any(overlap).(*[blockSize]float32), any(&d.scratch).(*[blockSize]float32), any(&d.window).(*[blockSize]float32)
		audiodsp.Overlap.Best(dst, last[:half], next[:half], window[:])
	case []int16:
		last, next, window := any(overlap).(*[blockSize]int32), any(&d.scratch).(*[blockSize]int32), any(&d.window).(*[blockSize]int32)
		audiodsp.OverlapInt16(dst, last[:half], next[:half], window[:], uint(8+d.extraBits()))
	}
}

// separateOverlap makes the overlap of all channels from the overlap of a mix. It is not exact, but this is sufficient for
// one block.
func (d *decoder[T, O]) separateOverlap() {
	o := &d.overlap
	switch d.header.Mode {
	case ModeDualMono, ModeStereo:
		o[1] = o[0]
	case Mode2F2R:
		clear(o[2:4])
	case Mode2F1R:
		clear(o[2:3])
	case Mode3F, Mode3F1R, Mode3F2R:
		o[2] = o[1]
		clear(o[1:2])
		clear(o[3:fullChannels[d.header.Mode]])
	}
}

// mix mixes channels to stereo or mono. The first channels are also the output.
//
// Parameters:
//   - channels: the channels. They have one block or less.
//   - matrix: the levels. The first index is the output channel. For integers, 1 has the value 4096.
//   - count: the number of output channels, 1 or 2.
//   - sums: memory for the calculation.
func mix[S int16 | int32 | float32, L sample](channels [][]S, matrix *[2][maxChannels]L, count int, sums *[2][blockSize]float32) {
	if levels, isFloat := any(matrix).(*[2][maxChannels]float32); isFloat {
		mixFloat(any(channels).([][]float32), levels, sums[:count])
		return
	}
	left := channels[0]
	for i := range left {
		var sums [2]int64
		for j, c := range channels {
			sums[0] += int64(c[i]) * int64(matrix[0][j])
			sums[1] += int64(c[i]) * int64(matrix[1][j])
		}
		left[i] = S((sums[0] + 2048) >> 12)
		if count == 2 {
			channels[1][i] = S((sums[1] + 2048) >> 12)
		}
	}
}

// mixFloat is mix for floating-point numbers.
//
// Parameters:
//   - channels, matrix: refer to mix.
//   - sums: memory for each output channel.
func mixFloat(channels [][]float32, matrix *[2][maxChannels]float32, sums [][blockSize]float32) {
	n := len(channels[0])
	for i := range sums {
		sum := sums[i][:n]
		clear(sum)
		for j, c := range channels {
			audiodsp.MulAdd.Best(sum, c[:n], matrix[i][j])
		}
	}
	for i := range sums {
		copy(channels[i], sums[i][:n])
	}
}
