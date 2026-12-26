// Perceptual noise substitution of the AAC encoder
// Copyright (C) 2008-2009 Konstantin Shishkov
// Copyright (C) 2015 Rostislav Pehlivanov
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

// Ported to Go from libavcodec/aaccoder.c and libavcodec/aacenc_utils.h in FFmpeg 9.1.

package aac

import (
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// lowestNoise is the lowest frequency in Hz of the bands that noise can replace.
const lowestNoise = 4000

// noiseSearch contains the parameters for the selection of bands with noise.
type noiseSearch struct {
	cutoff    int     // The first coefficient that is not in the stream.
	frequency float32 // The distance between two coefficients in Hz.
	spread    float32 // The smallest spread of the energy.
	evenness  float32 // The smallest ratio between the energies of the windows in a group.
}

// newNoiseSearch makes the parameters for a channel.
//
// Parameters:
//   - c: the channel.
func (e *encoder) newNoiseSearch(c *codedChannel) noiseSearch {
	length := 1024 / c.windows
	return noiseSearch{
		cutoff:    e.bandwidth * 2 * length / e.sampleRate,
		frequency: float32(float32(e.sampleRate)*0.5) / float32(length),
		spread:    minimum(0.75, 0.9*maximum(0.5, e.lambda/100)),
		evenness:  minimum(0.7, e.lambda/140),
	}
}

// groupAudibility contains the results of the psychoacoustic model for a group of windows.
type groupAudibility struct {
	audibility
	smallest, largest float32 // The smallest and the largest energy of a window.
}

// groupOf returns the results of the psychoacoustic model for a band of a group.
//
// Parameters:
//   - heard: the results of the model.
//   - index: the index of the band.
//   - count: the number of windows in the group.
func groupOf(heard *bandTable[audibility], index, count int) groupAudibility {
	g := groupAudibility{audibility{spread: 2}, heard[index].energy, heard[index].energy}
	for i := range count {
		a := &heard[index+i*bandStride]
		g.energy += a.energy
		g.threshold += a.threshold
		g.spread = minimum(g.spread, a.spread)
		g.smallest = minimum(g.smallest, a.energy)
		g.largest = maximum(g.largest, a.energy)
	}
	return g
}

// markNoise finds the bands that noise can replace.
//
// Parameters:
//   - c: the channel.
//   - channel: the number of the channel.
func (e *encoder) markNoise(c *codedChannel, channel int) {
	s := e.newNoiseSearch(c)
	for index, b := range c.each {
		start := int(c.starts[b])
		frequency := float32(start) * s.frequency
		c.allowsNoise[index] = false
		if frequency < lowestNoise || start >= s.cutoff {
			continue
		}
		g := groupOf(&e.model.channels[channel].result, index, int(c.groups[c.window(index)]))
		c.noiseEnergy[index] = g.energy
		boost := maximum(float32(0.88*frequency)/lowestNoise, 1)
		if g.energy < 2*g.threshold && g.energy > g.threshold*0.25 {
			// Without the noise, the encoder possibly removes this band.
			c.allowsNoise[index] = g.spread >= s.spread && g.smallest >= float32(0.2*g.largest)
			continue
		}
		c.allowsNoise[index] = !(g.energy < float32(g.threshold*root(1.5/boost)) || g.spread < s.spread ||
			g.smallest < float32(s.evenness*g.largest))
	}
}

// findNoise replaces bands with noise if this has a lower cost.
//
// Parameters:
//   - c: the channel.
//   - channel: the number of the channel.
func (e *encoder) findNoise(c *codedChannel, channel int) {
	s := e.newNoiseSearch(c)
	heard := &e.model.channels[channel].result
	limitRatio := 1.948 * (100 / e.lambda)
	bias := clip(4*120/e.lambda, 0.25, 4)
	kinds := c.kinds // The kinds before the search.
	var next nextBands
	next.find(c)
	previousNoise, hasNoise, previousScale := 0, false, -1
	for index, b := range c.each {
		start := int(c.starts[b])
		frequency := float32(start) * s.frequency
		keep := func() {
			if !c.isEmpty[index] {
				previousScale = c.scales[index]
			}
		}
		if frequency < lowestNoise || start >= s.cutoff {
			keep()
			continue
		}
		w := c.window(index)
		count := int(c.groups[w])
		g := groupOf(heard, index, count)
		boost := maximum(float32(0.88*frequency)/lowestNoise, 1)
		// Noise can replace a band if the band is similar to noise, if its energy is near the threshold, and if all windows of
		// the group have a similar energy.
		isEmpty := c.isEmpty[index]
		if !isEmpty && !next.canRemove(c, previousScale, index) ||
			(isEmpty || kinds[index] == 0) && g.energy < float32(g.threshold*root(1/boost)) || g.spread < s.spread ||
			!isEmpty && kinds[index] != 0 && g.energy > float32(float32(g.threshold*limitRatio)*boost) ||
			g.smallest < float32(s.evenness*g.largest) {
			c.noiseEnergy[index] = g.energy
			keep()
			continue
		}
		target := g.energy * minimum(1, g.spread*g.spread)
		scale := min(max(roundAway(float32(libm.Log232(target)*2)), -100), 155)
		if step := scale - previousNoise; hasNoise && (step < -maxScaleStep || step > maxScaleStep) {
			keep()
			continue
		}
		thresholdRatio := clip(2.5*lowestNoise/frequency, 0.5, 2.5) * bias
		var usual, noise, noiseEnergy float32
		for i := range count {
			at, width := (w+i)*shortStride+start, c.width(b)
			a := &heard[index+i*bandStride]
			noiseEnergy += e.noiseEnergy(width, scale)
			band := c.coefficients[at:][:width]
			powers := &e.buffers[0]
			toPowers.Best(powers[:width], band)
			usual += e.quantizer.cost(band, powers[:], c.scales[index+i*bandStride], kinds[index+i*bandStride],
				e.lambda/a.threshold).total
			noise += a.energy / (a.spread * a.spread) * e.lambda * thresholdRatio / a.threshold
		}
		// These are the approximate numbers of bits for the scale factor and the codebook.
		if b != 0 && c.kinds[index-1] == bandNoise {
			noise += 5
		} else {
			noise += 9
		}
		ratio := target / noiseEnergy
		c.noiseEnergy[index] = ratio * target
		if isEmpty || kinds[index] == 0 || ratio > 0.85 && ratio < 1.25 && noise < usual {
			c.kinds[index] = bandNoise
			c.isEmpty[index] = false
			previousNoise, hasNoise = scale, true
		} else {
			keep()
		}
	}
}

// noiseEnergy returns the energy of a band after the decoder replaced it with noise.
//
// Parameters:
//   - width: the number of coefficients.
//   - scale: the scale factor.
func (e *encoder) noiseEnergy(width, scale int) float32 {
	noise := e.buffers[0][:width]
	for i := range noise {
		e.random = e.random*1664525 + 1013904223
		noise[i] = float32(int32(e.random))
	}
	audiodsp.Scale.Best(noise, noise, -floatGains[scale-lowestExponent]/root(energy(noise)))
	return energy(noise)
}
