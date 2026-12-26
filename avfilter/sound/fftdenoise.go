// the filter afftdn, which reduces noise
// Copyright (c) 2018 The FFmpeg Project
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

// Ported to Go from libavfilter/af_afftdn.c in FFmpeg 9.1.

package sound

import (
	"math"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	registerEffects(effectKind{
		name: "afftdn", description: "Denoise audio samples using FFT.", timeline: avfilter.InternalTimeline, formats: realFormats, wrap: withBlocks,
		options: []string{
			"noise_reduction", "noise_floor", "noise_type", "band_noise", "residual_floor", "track_noise", "track_residual", "output_mode",
			"adaptivity", "floor_offset", "noise_link", "band_multiplier", "sample_noise", "gain_smooth",
		},
		aliases: map[string]string{
			"nr": "noise_reduction", "nf": "noise_floor", "nt": "noise_type", "bn": "band_noise", "rf": "residual_floor", "tn": "track_noise",
			"tr": "track_residual", "om": "output_mode", "ad": "adaptivity", "fo": "floor_offset", "nl": "noise_link", "bm": "band_multiplier",
			"sn": "sample_noise", "gs": "gain_smooth",
		},
		make: func(o *avutil.Options) (processor, error) {
			float := func(name string, value, low, high float64) float64 { return float64(single(o, name, value, low, high)) }
			d := &fftDenoiser{
				reduction: float("noise_reduction", 12, .01, 97), noiseFloor: float("noise_floor", -50, -80, -20),
				residualFloor: float("residual_floor", -38, -80, -20), adaptivity: float("adaptivity", .5, 0, 1),
				floorOffset: float("floor_offset", 1, -2, 2), bandFactor: float("band_multiplier", 1.25, .2, 5),
				kind: o.NamedInt("noise_type", noiseWhite, 0, noiseCustom, map[string]int{
					"white": noiseWhite, "w": noiseWhite, "vinyl": noiseVinyl, "v": noiseVinyl, "shellac": noiseShellac, "s": noiseShellac,
					"custom": noiseCustom, "c": noiseCustom,
				}),
				custom: o.String("band_noise", ""), trackNoise: o.Bool("track_noise", false), trackResidual: o.Bool("track_residual", false),
				output: o.NamedInt("output_mode", denoisedSound, 0, removedNoise, map[string]int{
					"input": noisySound, "i": noisySound, "output": denoisedSound, "o": denoisedSound, "noise": removedNoise, "n": removedNoise,
				}),
				link:   o.NamedInt("noise_link", linkSmallest, 0, linkMean, map[string]int{"none": linkNone, "min": linkSmallest, "max": linkLargest, "average": linkMean}),
				smooth: o.Int("gain_smooth", 0, 0, 50),
			}
			// This option has an effect only if a program sends commands to the filter.
			o.NamedInt("sample_noise", 0, 0, 2, map[string]int{"none": 0, "start": 1, "begin": 1, "stop": 2, "end": 2})
			d.realProcessor = realProcessor{single: runFFTDenoiser[float32](d), double: runFFTDenoiser[float64](d)}
			return d, nil
		},
	})
}

// These are the values of the option noise_type.
const (
	noiseWhite = iota
	noiseVinyl
	noiseShellac
	noiseCustom
)

// These are the values of the option noise_link. The link selects the noise floor for all channels.
const (
	linkNone = iota
	linkSmallest
	linkLargest
	linkMean
)

const (
	noiseBands = 15 // The number of frequency bands in a noise profile.
	noiseOrder = 5  // The number of coefficients in the polynomial for the frequencies above the last band.
)

// decibel returns the natural logarithm of the ratio of powers for 1 dB. It is a function, because a constant expression in Go is more
// accurate than the calculation in C.
func decibel() float64 {
	logarithm := float64(math.Ln10)
	return logarithm * 0.1
}

// fftDenoiser reduces the frequencies in which there is only noise.
type fftDenoiser struct {
	realProcessor
	reduction, noiseFloor, residualFloor float64 // These values are in dB.
	adaptivity, floorOffset, bandFactor  float64
	kind                                 int
	custom                               string // The noise profile of the user.
	trackNoise, trackResidual            bool
	output, link, smooth                 int

	rate          float32
	step          int // The number of samples in a frame.
	size          int // The size of the transform.
	centers       [noiseBands]int
	extrapolation [noiseOrder][noiseOrder]float64 // The matrix for the polynomial, as factors.
	window        []float64
	floor         float64   // The energy for the lowest noise floor.
	bandOfBin     []int     // The band of each frequency.
	riseTime      []float64 // The part of the present energy in the energy of a band.
	spread        []float64 // A matrix with the effect of each band on the other bands.
	startEnergy   []float64 // The energy in each band before the first window. As in FFmpeg, it comes from the calculation of spread.
	started       bool
	channels      []*fftDenoiserChannel
}

// fftDenoiserChannel has the state of a channel. The slices have one value for each frequency, if there is no other description.
type fftDenoiserChannel struct {
	profile                 [noiseBands]float64 // The noise in each band, in dB.
	noiseFloor              float64
	usedFloor, usedResidual float64 // The values for which the other fields are valid.
	usedReduction           float64
	gain                    float64   // The smallest gain. It is larger than 1, because the filter divides by it.
	relativeNoise           []float64 // The noise for a noise floor of 1.
	noise, smallNoise       []float64 // The energy of the noise. If the signal is less than smallNoise, the filter uses the full reduction.
	prior                   []float64 // The ratio of the signal to the noise in the window before.
	priorBands              []float64 // The energy in each band in the window before.
	magnitudes, clean       []float64
	bands, spreadBands      []float64 // The energy in each band.
	gains, smoothGains      []float64
	sum                     []float64 // The sum of the output windows. It has one value for each sample.
}

// block returns the number of samples in a frame.
func (d *fftDenoiser) block() int { return d.step }

// prepare calculates the tables for the properties of the input.
//
// Parameters:
//   - in: the input.
func (d *fftDenoiser) prepare(in *avfilter.Link) {
	d.rate, d.step = float32(in.SampleRate), int(float32(in.SampleRate)/80)
	length := 3 * d.step
	for d.size = 1; d.size <= length; d.size *= 2 {
	}
	bins := d.size/2 + 1
	d.setCenters()
	for j := range noiseOrder {
		for k := range noiseOrder {
			d.extrapolation[k][j] = 0
			for band := range noiseBands {
				d.extrapolation[k][j] += libm.FastPow(float64(band), float64(j+k))
			}
		}
	}
	factorize(&d.extrapolation)
	d.bandOfBin = make([]int, bins)
	for i := range d.bandOfBin {
		d.bandOfBin[i] = int(math.RoundToEven(float64(d.bandFactor * barkOf(0.5*float64(i)*float64(d.rate)/float64(d.size)))))
	}
	bands := d.bandOfBin[bins-1] + 1
	d.setSpread(bands)
	d.riseTime = make([]float64, bands)
	time, band := float64(float32(d.step)/d.rate), 0
	for i, next := range d.bandOfBin {
		if next > band {
			frequency := float64(float32(i-1) * d.rate / float32(d.size))
			d.riseTime[band] = libm.FastExp(-time / min(0.008+2.2/frequency, 0.03))
			band = next
		}
	}
	d.window = make([]float64, length)
	scale, weight := math.Sqrt(8/(9*float64(d.size))), 0.0
	for i := range d.window {
		v := libm.Sin(float64(i) * math.Pi / float64(length))
		d.window[i] = v * (scale * v)
		weight += float64(d.window[i] * d.window[i])
	}
	d.floor = (1 << 48) * libm.FastExp(-23.025558369790467) * (0.5 * weight)
	d.started, d.channels = false, make([]*fftDenoiserChannel, in.Layout.Channels)
	for i := range d.channels {
		d.channels[i] = d.newChannel(bins, bands)
	}
}

// setCenters calculates the center frequencies of the bands of a noise profile.
func (d *fftDenoiser) setCenters() {
	d.centers[0] = 80
	for i := 1; i < noiseBands; i++ {
		v := int(math.RoundToEven(float64(1.5*float64(d.centers[i-1])) + 5))
		switch {
		case v < 1000:
			v = 10 * (v / 10)
		case v < 5000:
			v = 50 * ((v + 20) / 50)
		case v < 15000:
			v = 100 * ((v + 45) / 100)
		default:
			v = 1000 * ((v + 495) / 1000)
		}
		d.centers[i] = v
	}
}

// setSpread calculates the effect of each band on the other bands.
//
// Parameters:
//   - bands: the number of bands.
func (d *fftDenoiser) setSpread(bands int) {
	d.spread, d.startEnergy = make([]float64, bands*bands), make([]float64, bands)
	sizes := make([]float64, bands)
	for _, band := range d.bandOfBin {
		sizes[band]++
	}
	higher, lower := libm.FastPow(0.1, 2.5/d.bandFactor), libm.FastPow(0.1, 1/d.bandFactor)
	for i := range bands {
		row := d.spread[i*bands:][:bands]
		for j := range row {
			switch {
			case j < i:
				row[j] = libm.FastPow(lower, float64(i-j))
			case j > i:
				row[j] = libm.FastPow(higher, float64(j-i))
			default:
				row[j] = 1
			}
		}
		for j, v := range row {
			d.startEnergy[i] += float64(v * sizes[j])
		}
		exponent := 1.45 + 0.1*float64(i)/d.bandFactor
		if i >= int(math.RoundToEven(12*d.bandFactor)) {
			exponent = 2.5 - float64(0.2*(float64(i)/d.bandFactor-14))
		}
		factor := min(max(libm.FastPow(0.1, exponent), libm.FastPow(0.1, 2.5)), libm.FastPow(0.1, 1)) / d.startEnergy[i]
		for j := range row {
			row[j] *= factor
		}
	}
}

// barkOf converts a frequency to the Bark scale.
//
// Parameters:
//   - x: the frequency in Hz.
func barkOf(x float64) float64 {
	d := x / 7500
	return float64(13*libm.Atan2(7.6e-4*x, 1)) + float64(3.5*libm.Atan2(d*d, 1))
}

// newChannel makes the state of a channel.
//
// Parameters:
//   - bins: the number of frequencies.
//   - bands: the number of bands.
func (d *fftDenoiser) newChannel(bins, bands int) *fftDenoiserChannel {
	c := &fftDenoiserChannel{noiseFloor: d.noiseFloor, sum: make([]float64, len(d.window))}
	for _, p := range []*[]float64{&c.relativeNoise, &c.noise, &c.smallNoise, &c.prior, &c.magnitudes, &c.clean, &c.gains, &c.smoothGains} {
		*p = make([]float64, bins)
	}
	c.priorBands, c.bands, c.spreadBands = slices.Clone(d.startEnergy), make([]float64, bands), make([]float64, bands)
	switch d.kind {
	case noiseVinyl:
		d.setCurve(&c.profile, 50, 500.5, 2125)
	case noiseShellac:
		d.setCurve(&c.profile, 1, 500, 1e10)
	case noiseCustom:
		texts := strings.FieldsFunc(d.custom, func(r rune) bool { return r == '|' || r == ' ' })
		for i, text := range texts[:min(len(texts), noiseBands)] {
			var v float32
			if cscan.Scan(text, "%f", &v) != 1 {
				break
			}
			c.profile[i] = min(max(float64(v), -24), 24)
		}
	}
	mean := 0.0
	for _, v := range c.profile {
		mean += v
	}
	mean /= noiseBands
	for i := range c.profile {
		c.profile[i] -= mean
	}
	d.setParameters(c)
	return c
}

// setCurve calculates a noise profile from the equalization of a record player.
//
// Parameters:
//   - profile: receives the profile.
//   - a, b, c: the frequencies at which the slope changes.
func (d *fftDenoiser) setCurve(profile *[noiseBands]float64, a, b, c float64) {
	level := func(ratio float64) float64 { return 10 * libm.FastLog(1+float64(ratio*ratio)) / math.Ln10 }
	for i, center := range d.centers {
		f := float64(center)
		profile[i] = -level(a/f) + level(b/f) - level(f/c)
	}
}

// factorize changes a matrix to its factors for the function [solveFactors].
//
// Parameters:
//   - a: the matrix.
func factorize(a *[noiseOrder][noiseOrder]float64) {
	for i := range noiseOrder - 1 {
		for j := i + 1; j < noiseOrder; j++ {
			d := a[i][j] / a[i][i]
			a[i][j] = d
			for k := i + 1; k < noiseOrder; k++ {
				a[k][j] -= float64(d * a[k][i])
			}
		}
	}
}

// solveFactors solves a system of linear equations. The result replaces the constants of the equations.
//
// Parameters:
//   - a: the matrix after the function [factorize].
//   - v: the constants.
func solveFactors(a *[noiseOrder][noiseOrder]float64, v *[noiseOrder]float64) {
	for i := range noiseOrder - 1 {
		for j := i + 1; j < noiseOrder; j++ {
			v[j] -= float64(a[i][j] * v[i])
		}
	}
	for i := noiseOrder - 1; i >= 0; i-- {
		d := v[i]
		for j := i + 1; j < noiseOrder; j++ {
			d -= float64(a[j][i] * v[j])
		}
		v[i] = d / a[i][i]
	}
}

// aboveProfile returns the noise at the highest frequency. The calculation uses a polynomial for the bands of the profile.
//
// Parameters:
//   - profile: the noise profile.
func (d *fftDenoiser) aboveProfile(profile *[noiseBands]float64) float64 {
	var factors [noiseOrder]float64
	for i := range factors {
		for band, v := range profile {
			factors[i] += float64(libm.FastPow(float64(band), float64(i)) * v)
		}
	}
	solveFactors(&d.extrapolation, &factors)
	ratio := 0.5 * float64(d.rate) / float64(d.centers[noiseBands-1])
	position := 15 + libm.FastLog(ratio/1.5)/libm.FastLog(1.5)
	sum, product := 0.0, 1.0
	for _, factor := range factors {
		sum += float64(product * factor)
		product *= position
	}
	return sum
}

// setParameters calculates the noise for each frequency after a change of the noise floor.
//
// Parameters:
//   - c: the channel.
func (d *fftDenoiser) setParameters(c *fftDenoiserChannel) {
	c.usedFloor = c.noiseFloor
	if d.trackResidual {
		c.usedFloor = max(c.usedFloor, d.residualFloor)
		c.usedReduction = max(c.usedFloor-d.residualFloor+100, 0)
	} else {
		c.usedReduction = d.reduction
	}
	level := d.floor * libm.FastExp((100+c.usedFloor)*decibel())
	c.gain = libm.FastExp(c.usedReduction * (0.5 * decibel()))
	scale := 1 / float64(c.gain*c.gain)
	d.setRelativeNoise(c)
	for i, v := range c.relativeNoise {
		c.noise[i] = max(level*v, 1)
		c.smallNoise[i] = scale * c.noise[i]
	}
}

// setRelativeNoise calculates the noise for each frequency from the noise profile.
//
// Parameters:
//   - c: the channel.
func (d *fftDenoiser) setRelativeNoise(c *fftDenoiserChannel) {
	next, band := c.profile[0], 0
	last, start, end := 0.0, 0, 0
	for i := range c.relativeNoise {
		if i == end {
			start, last = end, next
			if band >= noiseBands {
				end, next = len(c.relativeNoise), d.aboveProfile(&c.profile)
			} else {
				end, next = int(float32(d.size*d.centers[band])/d.rate), c.profile[band]
			}
			band++
		}
		width := float64(end - start)
		c.relativeNoise[i] = libm.FastExp((float64(last*(float64(end-i)/width)) + float64(next*(float64(i-start)/width))) * decibel())
	}
}

// linkFloors selects one noise floor for all channels.
func (d *fftDenoiser) linkFloors() {
	mean, low, high := 0.0, math.MaxFloat64, -math.MaxFloat64
	for _, c := range d.channels {
		mean += c.noiseFloor
		low, high = min(low, c.noiseFloor), max(high, c.noiseFloor)
	}
	floors := map[int]float64{linkSmallest: low, linkLargest: high, linkMean: mean / float64(len(d.channels))}
	for _, c := range d.channels {
		if floor, ok := floors[d.link]; ok {
			c.noiseFloor = floor
		}
		if c.noiseFloor != c.usedFloor {
			d.setParameters(c)
		}
	}
}

// findFloor changes the noise floor if the present window contains only noise. Noise has a flat spectrum.
//
// Parameters:
//   - c: the channel.
func (d *fftDenoiser) findFloor(c *fftDenoiserChannel) {
	logarithms, mean, count := 0.0, 0.0, 0
	for _, v := range c.magnitudes {
		if v > d.floor {
			logarithms += libm.FastLog(v)
			mean += v
			count++
		}
	}
	mean /= float64(max(count, 1))
	if !(libm.FastExp(logarithms/float64(max(count, 1)))/mean > 0.8) {
		return
	}
	largest := 0.0
	for _, v := range c.magnitudes {
		largest = max(largest, math.Abs(v-mean))
	}
	offset := float64(d.floorOffset * (largest / mean))
	// Silence also counts as noise.
	floor := limited(float64(10*libm.Log10(mean))-100+offset, -90, -20)
	c.noiseFloor = float64(0.1*floor) + float64(c.noiseFloor*0.9)
	d.setParameters(c)
}

// calculateGains returns the gain for each frequency.
//
// Parameters:
//   - c: the channel. Its field magnitudes contains the signal.
func (d *fftDenoiser) calculateGains(c *fftDenoiserChannel) []float64 {
	present := 1.0
	if d.started {
		present = d.adaptivity
	}
	before := 1 - present
	for i, magnitude := range c.magnitudes {
		power := float64(magnitude * magnitude)
		ratio := power / c.noise[i]
		signal := float64(present*c.prior[i]) + float64(before*max(ratio-1, 0))
		gain := signal / (1 + signal)
		square := float64(gain * gain)
		c.prior[i], c.clean[i], c.gains[i] = ratio*square, power*square, gain
	}
	if d.trackNoise {
		d.findFloor(c)
	}
	clear(c.bands)
	for i, v := range c.clean {
		c.bands[d.bandOfBin[i]] += v
	}
	for i, v := range c.bands {
		if rise := d.riseTime[i]; rise != 0 {
			v = max(v, float64(rise*v)+float64((1-rise)*c.priorBands[i]))
		}
		c.bands[i], c.priorBands[i] = v, v
	}
	for i := range c.spreadBands {
		sum := 0.0
		for j, v := range d.spread[i*len(c.bands):][:len(c.bands)] {
			sum += float64(v * c.bands[j])
		}
		c.spreadBands[i] = sum
	}
	for i, band := range d.bandOfBin {
		switch amount := c.spreadBands[band]; {
		case amount > c.noise[i]:
			c.gains[i] = 1
		case amount > c.smallNoise[i]:
			c.gains[i] = limitGain(c.gains[i], math.Sqrt(c.noise[i]/amount))
		default:
			c.gains[i] = limitGain(c.gains[i], c.gain)
		}
	}
	if d.smooth == 0 {
		return c.gains
	}
	copy(c.smoothGains, c.gains)
	for i := d.smooth; i < len(c.gains)-d.smooth; i++ {
		center, sum, weights := c.gains[i], 0.0, 0.0
		for _, v := range c.gains[i-d.smooth : i+d.smooth+1] {
			weight := 1 - math.Abs(v-center)
			sum += float64(v * weight)
			weights += weight
		}
		c.smoothGains[i] = sum / weights
	}
	return c.smoothGains
}

// limitGain changes a gain such that it is not smaller than a limit.
//
// Parameters:
//   - gain: the gain.
//   - limit: the inverse value of the limit.
func limitGain(gain, limit float64) float64 {
	switch {
	case gain > 1:
		return (float64(limit*gain) - 1) / (limit + gain - 2)
	case gain < 1:
		return (float64(limit*gain) - float64(2*gain) + 1) / (limit - gain)
	}
	return 1
}

// runFFTDenoiser makes the function that changes the samples for one precision.
//
// Parameters:
//   - d: the filter.
func runFFTDenoiser[F real](d *fftDenoiser) func(in *avfilter.Link) change {
	return func(in *avfilter.Link) change {
		const scale = 1 << 23
		d.prepare(in)
		forward, _ := tx.New[F](tx.RDFT, d.size, false, 1, 0)
		inverse, _ := tx.New[F](tx.RDFT, d.size, true, 1, 0)
		samples, spectrum := make([]F, d.size+2), make([]F, d.size+2)
		windows := make([][]F, len(d.channels))
		for i := range windows {
			windows[i] = make([]F, len(d.window))
		}
		return func(frame *avutil.Frame, disabled bool) {
			output := d.output
			if disabled {
				output = noisySound
			}
			if d.trackNoise {
				d.linkFloors()
			}
			eachChannel(frame, func(i int, out []F, _ int) {
				window, c := windows[i], d.channels[i]
				rest := window[copy(window, window[d.step:]):]
				clear(rest[copy(rest, out):])
				for j, v := range window {
					samples[j] = F(float64(d.window[j]*float64(v)) * scale)
				}
				clear(samples[len(window):])
				forward.Real(spectrum, samples, 1)
				bins := tx.ToComplex(spectrum)
				for j, v := range bins {
					c.magnitudes[j] = libm.Hypot(float64(v.Re), float64(v.Im))
				}
				for j, gain := range d.calculateGains(c) {
					bins[j].Re *= F(gain)
					bins[j].Im *= F(gain)
				}
				inverse.Real(samples, spectrum, 1)
				for j, weight := range d.window {
					c.sum[j] += float64(weight * float64(samples[j]) / scale)
				}
				for j := range out {
					switch output {
					case noisySound:
						out[j] = window[j]
					case denoisedSound:
						out[j] = F(c.sum[j])
					case removedNoise:
						out[j] = F(float64(window[j]) - c.sum[j])
					}
				}
				clear(c.sum[copy(c.sum, c.sum[d.step:]):])
			})
			d.started = true
		}
	}
}
