// The filters asdr, apsnr, asisdr and drmeter, which measure the quality of a sound.
// Copyright (c) 2018-2021 Paul B Mahol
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

// Ported to Go from libavfilter/af_asdr.c and libavfilter/af_drmeter.c in FFmpeg 9.1.

package sound

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	pads := []avfilter.Pad{{Name: "input0", Type: avutil.MediaAudio}, {Name: "input1", Type: avutil.MediaAudio}}
	for _, m := range []distortionMeter{
		{name: "asdr", title: "SDR", description: "Measure Audio Signal-to-Distortion Ratio.", result: signalToDistortion},
		{name: "apsnr", title: "PSNR", description: "Measure Audio Peak Signal-to-Noise Ratio.", result: peakToNoise},
		{name: "asisdr", title: "SI-SDR", description: "Measure Audio Scale-Invariant Signal-to-Distortion Ratio.", result: scaledSignalToDistortion},
	} {
		avfilter.Register(&avfilter.Descriptor{
			Name: m.name, Description: m.description, Inputs: pads, Outputs: avfilter.AudioPads, Timeline: avfilter.InternalTimeline, KeepsSamples: true,
			New: func(c *avfilter.Context, _ *avutil.Options) (avfilter.Filter, error) {
				d := &distortion{distortionMeter: m, pairedInputs: pairedInputs{context: c, formats: realFormats}}
				d.combine = d.measure
				return d, nil
			},
		})
	}
	avfilter.Register(&avfilter.Descriptor{
		Name: "drmeter", Description: "Measure audio dynamic range.", Options: []string{"length"},
		Inputs: avfilter.AudioPads, Outputs: avfilter.AudioPads, KeepsSamples: true,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &rangeMeter{context: c, length: o.Float("length", 3, 0.01, 10)}, nil
		},
	})
}

// distortionMeter describes a filter that compares two sounds.
type distortionMeter struct {
	name, title, description string
	result                   func(e energies, d *distortion) float64 // Returns the number of decibels.
}

// energies contains sums for a channel.
type energies struct{ first, second, product, difference float64 }

// distortion compares two sounds. It shows the result at the end.
type distortion struct {
	pairedInputs
	distortionMeter
	channels []energies
	samples  int64
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (d *distortion) ConfigureOutput(out *avfilter.Link) error {
	d.channels = make([]energies, out.Layout.Channels)
	return nil
}

// measure compares two frames, and then sends the first one.
//
// Parameters:
//   - first, second: the frames.
func (d *distortion) measure(first, second *avutil.Frame) error {
	if !d.context.Disabled {
		if first.SampleFormat == avutil.SampleDoublePlanar {
			addEnergies[float64](d.channels, first, second)
		} else {
			addEnergies[float32](d.channels, first, second)
		}
	}
	d.samples += int64(first.Samples)
	second.Release()
	return d.context.Outputs[0].Push(first)
}

// addEnergies adds the samples of two frames to the sums. The products have the precision of the samples.
//
// Parameters:
//   - channels: the sums for each channel.
//   - first, second: the frames.
func addEnergies[F real](channels []energies, first, second *avutil.Frame) {
	others, _ := channelViews[F](second)
	eachChannel(first, func(c int, samples []F, _ int) {
		var sum energies
		other := others[c][:len(samples)]
		for i, x := range samples {
			y := other[i]
			sum.first += float64(F(x * x))
			sum.second += float64(F(y * y))
			sum.product += float64(F(x * y))
			sum.difference += float64(F((x - y) * (x - y)))
		}
		e := &channels[c]
		e.first += sum.first
		e.second += sum.second
		e.product += sum.product
		e.difference += sum.difference
	})
}

// Close implements [io.Closer] without an error. It shows the result for each channel.
func (d *distortion) Close() {
	for c, e := range d.channels {
		d.context.Log("%s ch%d: %s dB", d.title, c, avutil.Format("%.6g", d.result(e, d)))
	}
}

// signalToDistortion compares the energy of the first sound with the energy of the difference.
//
// Parameters:
//   - e: the sums.
func signalToDistortion(e energies, _ *distortion) float64 {
	return 10 * libm.Log10(e.first/e.difference)
}

// scaledSignalToDistortion is the same as [signalToDistortion], but a different volume of the second sound has no effect.
//
// Parameters:
//   - e: the sums.
func scaledSignalToDistortion(e energies, _ *distortion) float64 {
	scale := e.product / e.second
	signal := float64(float64(scale*scale) * e.second)
	return 10 * libm.Log10(signal/max(0, e.first+signal-float64(float64(2*scale)*e.product)))
}

// peakToNoise compares the largest number of the sample format with the energy of the difference. As in FFmpeg, the result is
// not in decibels.
//
// Parameters:
//   - e: the sums.
//   - d: the filter.
func peakToNoise(e energies, d *distortion) float64 {
	if !(e.difference > 0) {
		return math.Inf(1)
	}
	peak := math.MaxFloat32
	if d.context.Inputs[0].SampleFormat == avutil.SampleDoublePlanar {
		peak = math.MaxFloat64
	}
	return float64(2*libm.Log(peak)) - libm.Log(float64(d.samples)/e.difference)
}

// rangeLevels is the number of levels that [rangeMeter] can tell apart.
const rangeLevels = 32768

// rangeMeter measures the dynamic range. This is the relation between the peaks and the volume of the loudest parts.
type rangeMeter struct {
	context  *avfilter.Context
	length   float64 // The duration of a block in seconds.
	size     int64   // The number of samples in a block.
	channels []rangeChannel
}

// rangeChannel has the results for a channel.
type rangeChannel struct {
	samples, blocks int64
	peak, sum       float32
	peaks, volumes  [rangeLevels + 1]uint32 // The number of blocks for each level.
}

// Negotiate implements [avfilter.Negotiator].
func (r *rangeMeter) Negotiate() error {
	r.context.SetCommon(avfilter.Formats{SampleFormats: avfilter.NewList(avutil.SampleFloatPlanar, avutil.SampleFloat)})
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (r *rangeMeter) ConfigureInput(in *avfilter.Link) error {
	r.size = int64(math.RoundToEven(float64(r.length * float64(in.SampleRate))))
	r.channels = make([]rangeChannel, in.Layout.Channels)
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (r *rangeMeter) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	eachChannel(frame, func(c int, samples []float32, step int) {
		channel := &r.channels[c]
		for i := 0; i < len(samples); i += step {
			x := samples[i]
			channel.peak = max(channel.peak, x, -x)
			channel.sum += float32(x * x)
			if channel.samples++; channel.samples >= r.size {
				channel.finishBlock()
			}
		}
	})
	return r.context.Outputs[0].Push(frame)
}

// rangeLevel converts a sample to a level.
//
// Parameters:
//   - x: the sample.
func rangeLevel(x float32) int {
	return min(max(int(math.RoundToEven(float64(float32(x*rangeLevels)))), 0), rangeLevels)
}

// finishBlock adds the levels of a block to the histograms.
func (c *rangeChannel) finishBlock() {
	c.volumes[rangeLevel(singleMath.sqrt(2*c.sum/float32(c.samples)))]++
	c.peaks[rangeLevel(c.peak)]++
	c.peak, c.sum, c.samples = 0, 0, 0
	c.blocks++
}

// result returns the dynamic range in decibels.
func (c *rangeChannel) result() float32 {
	loudest := int64(math.RoundToEven(float64(float32(0.2 * float32(c.blocks)))))
	c.finishBlock()

	// The result uses the second-highest peak.
	peak, found := rangeLevels, false
	for i := rangeLevels; i >= 0; i-- {
		if n := c.peaks[i]; n > 1 || n == 1 && found {
			peak = i
			break
		} else if n == 1 {
			found = true
		}
	}
	var sum float32
	for i, n := rangeLevels, int64(0); i >= 0 && n < loudest; i-- {
		level := float32(i) / rangeLevels
		sum += float32(float32(level*level) * float32(c.volumes[i]))
		n += int64(c.volumes[i])
	}
	return 20 * libm.Log1032(float32(peak)/rangeLevels/singleMath.sqrt(sum/float32(loudest)))
}

// Close implements [io.Closer] without an error. It shows the results.
func (r *rangeMeter) Close() {
	if len(r.channels) == 0 {
		return
	}
	var sum float32
	for i := range r.channels {
		if r.channels[i].samples == 0 {
			r.context.Log("No data, dynamic range not measurable")
			return
		}
		result := r.channels[i].result()
		sum += result
		r.context.Log("Channel %d: DR: %s", i+1, avutil.Format("%.6g", float64(result)))
	}
	r.context.Log("Overall DR: %s", avutil.Format("%.6g", float64(sum/float32(len(r.channels)))))
}
