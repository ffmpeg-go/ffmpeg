// the filter apsyclip, which cuts the peaks with a small quantity of audible distortion
// Copyright (c) 2014 - 2021 Jason Jang
// Copyright (c) 2021 Paul B Mahol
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

// Ported to Go from libavfilter/af_apsyclip.c in FFmpeg 9.1.

package sound

import (
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "apsyclip", Description: "Audio Psychoacoustic Clipper.",
		Options: []string{"level_in", "level_out", "clip", "diff", "adaptive", "iterations", "level"}, Inputs: avfilter.AudioPads, Outputs: avfilter.AudioPads,
		Timeline: avfilter.InternalTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			p := &psychoClipper{
				levelIn: o.Float("level_in", 1, 0.015625, 64), levelOut: o.Float("level_out", 1, 0.015625, 64), limit: o.Float("clip", 1, 0.015625, 1),
				difference: o.Bool("diff", false), adaptive: o.Float("adaptive", 0.5, 0, 1), iterations: o.Int("iterations", 10, 1, 20),
				loud: o.Bool("level", false),
			}
			p.context, p.process, p.output = c, p.clip, p.write
			return p, nil
		},
	})
}

// psychoClipper is the filter apsyclip. It cuts the peaks, and removes the part of the distortion that a person can hear.
type psychoClipper struct {
	overlapped
	levelIn, levelOut, limit, adaptive float64
	iterations                         int
	difference, loud                   bool // Send only the distortion, and increase the volume to the largest value.
	inverseWindow                      []float32
	margins                            []float32 // The permitted ratio of the sound to the distortion, for each frequency.
	spread                             []spreadCurve
	forward, inverse                   *tx.Transform[float32]
	block                              []float32 // The samples of a block with the window.
	distortion                         []float32 // The difference between the clipped sound and the block.
	buffer, spectrum                   []tx.Complex[float32]
	mask                               []float32 // The largest permitted distortion for each frequency.
}

// spreadCurve shows how a frequency hides the adjacent frequencies.
type spreadCurve struct {
	start  int // The distance from the frequency to the first value.
	values []float32
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (p *psychoClipper) ConfigureInput(in *avfilter.Link) (err error) {
	p.setQuarters(in.SampleRate)
	p.makeBlocks()
	p.inverseWindow = make([]float32, p.size)
	for i, v := range p.window {
		if v > 0.1 {
			p.inverseWindow[i] = 1 / v
		}
	}
	p.margins = marginCurve(p.size, in.SampleRate)
	// Frequencies that a person cannot hear do not hide other frequencies.
	p.spread = newSpreadCurves(128)
	p.block, p.distortion, p.mask = make([]float32, p.size), make([]float32, p.size), make([]float32, p.size/2+1)
	p.buffer, p.spectrum = make([]tx.Complex[float32], p.size), make([]tx.Complex[float32], p.size)
	p.forward, p.inverse, err = newTransforms(tx.FFT, p.size, 1)
	return err
}

// marginCurve returns the permitted ratio of the sound to the distortion, for each frequency.
//
// Parameters:
//   - size: the length of a transform.
//   - rate: the sample rate.
func marginCurve(size, rate int) []float32 {
	// Each point has a frequency in Hz and a ratio in dB.
	points := [][2]int{{0, 14}, {125, 14}, {250, 16}, {500, 18}, {1000, 20}, {2000, 20}, {4000, 20}, {8000, 17}, {16000, 14}, {20000, -10}}
	out := make([]float32, size/2+1)
	for i := range out {
		frequency := i * rate / size
		for len(points) > 1 && frequency >= points[1][0] {
			points = points[1:]
		}
		value := points[0][1]
		if len(points) > 1 {
			a, b := points[0], points[1]
			value += (frequency - a[0]) * (b[1] - a[1]) / (b[0] - a[0])
		}
		out[i] = libm.Pow32(10, float32(value)/20)
	}
	return out
}

// newSpreadCurves returns the curve for each frequency. Adjacent high frequencies use the same curve.
//
// Parameters:
//   - size: the number of frequencies.
func newSpreadCurves(size int) []spreadCurve {
	var out []spreadCurve
	for bin := 0; bin < size; bin = len(out) {
		start, end := bin*3/4, min(size, ((bin+1)*4+2)/3)
		curve, sum := spreadCurve{start - bin, make([]float32, end-start)}, float32(0)
		for i := range curve.values {
			slope := float32(40)
			if start+i < bin {
				slope = 80
			}
			distance := absolute(libm.Log32((float32(start+i) + 0.5) / (float32(bin) + 0.5)))
			curve.values[i] = libm.Exp32(-distance * slope)
			sum += curve.values[i]
		}
		for i := range curve.values {
			curve.values[i] /= sum
		}
		// There are two curves for each octave.
		for range max(1, 1<<bits.Len(uint(bin))/4) {
			out = append(out, curve)
		}
	}
	return out
}

// transform calculates the spectrum of real samples.
//
// Parameters:
//   - samples: the samples.
func (p *psychoClipper) transform(samples []float32) {
	for i, v := range samples {
		p.buffer[i] = tx.Complex[float32]{Re: v}
	}
	p.forward.Complex(p.spectrum, p.buffer, 1)
}

// level returns the level of a frequency, which includes the level of the negative frequency.
//
// Parameters:
//   - i: the index of the frequency in the spectrum.
func (p *psychoClipper) level(i int) float32 {
	if i == 0 || i == p.size/2 {
		return absolute(p.spectrum[i].Re)
	}
	return libm.Hypot32(p.spectrum[i].Re, p.spectrum[i].Im) * 2
}

// findMask calculates the largest permitted distortion from the spectrum of the sound.
func (p *psychoClipper) findMask() {
	clear(p.mask)
	audible := len(p.spread)
	for i, curve := range p.spread {
		level, first := p.level(i), i+curve.start
		for j := max(0, -first); j < len(curve.values) && first+j < audible; j++ {
			p.mask[first+j] += float32(curve.values[j] * level)
		}
	}
	for i := audible; i < len(p.mask); i++ {
		p.mask[i] = p.level(i)
	}
	for i, margin := range p.margins {
		p.mask[i] /= margin
	}
}

// addClipping cuts the peaks. It adds the necessary change to the distortion.
//
// Parameters:
//   - boost: a factor for the change.
func (p *psychoClipper) addClipping(boost float32) {
	for i, v := range p.block {
		limit, value := float32(p.limit*float64(p.window[i])), v+p.distortion[i]
		if value > limit {
			p.distortion[i] += float32((limit - value) * boost)
		} else if value < -limit {
			p.distortion[i] += float32((-limit - value) * boost)
		}
	}
}

// hideDistortion decreases the frequencies of the distortion that are higher than the mask.
func (p *psychoClipper) hideDistortion() {
	p.transform(p.distortion)
	for i, limit := range p.mask {
		excess := p.level(i) / limit
		if !(excess > 1) {
			continue
		}
		if i == 0 || i == p.size/2 {
			p.spectrum[i].Re /= excess
			continue
		}
		for _, j := range [2]int{i, p.size - i} {
			p.spectrum[j].Re /= excess
			p.spectrum[j].Im /= excess
		}
	}
	p.inverse.Complex(p.buffer, p.spectrum, 1)
	for i, v := range p.buffer {
		p.distortion[i] = v.Re / float32(p.size)
	}
}

// peak returns the largest level of the block with the distortion, relative to the limit.
func (p *psychoClipper) peak() (peak float32) {
	for i, v := range p.block {
		peak = max(peak, absolute((v+p.distortion[i])*p.inverseWindow[i]))
	}
	return float32(peak * float32(1/p.limit))
}

// clip adds the distortion for the new blocks to the sums.
func (p *psychoClipper) clip(*avutil.Frame) {
	for c, input := range p.inputs {
		// The input gets its gain one time only.
		for i := p.size - p.hop; i < p.size; i++ {
			input[i] = float32(float64(input[i]) * p.levelIn)
		}
		p.applyWindow(p.block, input)
		p.transform(p.block)
		p.findMask()
		clear(p.distortion)
		original := p.peak()
		peak, normal := original, p.iterations-p.iterations/3
		for i := range p.iterations {
			boost := float32(1)
			if i >= normal && peak < 2 { // The last iterations make larger changes.
				boost = 2
			}
			p.addClipping(boost)
			p.hideDistortion()
			peak = p.peak()

			// The next iteration permits more distortion.
			raise := float32(1.122) // This is 1 dB.
			if original > 1 && peak > 1 {
				if change := original - peak; i+1 < normal && change > 0 {
					raise = max(raise, min((original-1)/change, peak))
				} else {
					raise = max(raise, peak)
				}
			}
			raise = float32(1 + float64(float64(raise-1)*p.adaptive))
			for j := range p.mask {
				p.mask[j] *= raise
			}
		}
		p.addWindowed(p.sums[c], p.distortion, 1)
	}
}

// write writes the samples of a channel.
//
// Parameters:
//   - channel: the index of the channel.
//   - samples: the samples.
func (p *psychoClipper) write(channel int, samples []float32) {
	input := p.inputs[channel]
	if p.context.Disabled {
		copy(samples, input)
		return
	}
	level, gain := float32(1), float32(p.levelOut)
	if p.loud {
		level = float32(1 / p.limit)
	}
	for i := range samples {
		// The sum of the squares of 4 Hann windows is 1.5.
		v := p.sums[channel][i] / 1.5
		if !p.difference {
			v += input[i]
		}
		samples[i] = v * level * gain
	}
}
