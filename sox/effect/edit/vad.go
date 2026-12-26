// libSoX effect: Voice Activity Detector  (c) 2009 robs@users.sourceforge.net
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

// Ported to Go from src/vad.c in sox_ng 14.9.0.1.

package edit

import (
	"errors"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/sox/effect"
	"github.com/avsuite-go/ffmpeg/sox/internal/dsp"
)

func init() {
	effect.Register(&effect.Descriptor{Name: "vad", New: newVAD,
		Usage: "[-t trigger-level] [-T trigger-time] [-s search-time] [-g gap] [-p pre-trigger-time] [-b|-N|-n|-r|-f|-m|-M|-h|-l|-H|-L value]"})
}

// vad is the effect "vad", which removes the sound before the first speech. The times are in seconds and the frequencies in
// hertz.
type vad struct {
	bootTime                    float64 // The time for the first estimate of the noise.
	noiseUp, noiseDown          float64 // The time constants for the level of the noise.
	noiseReduction              float64
	measures                    float64 // The number of measurements in each second.
	duration                    float64 // The length of the sound for one measurement.
	smoothing                   float64 // The time constant for the spectrum.
	highPass, lowPass           float64 // The limits for the spectrum.
	highPassLifter, lowPassLift float64 // The limits for the pitch of the speech.
	triggerTime                 float64 // The time constant for the result.
	triggerLevel                float64
	searchTime, gap             float64
	preTrigger                  float64 // The length of the sound before the speech that stays.
}

// newVAD makes the effect "vad".
func newVAD(args []string) (effect.Effect, error) {
	v := &vad{
		bootTime: .35, noiseUp: .1, noiseDown: .01, noiseReduction: 1.35, measures: 20, duration: .1, smoothing: .4,
		highPass: 50, lowPass: 6000, highPassLifter: 150, lowPassLift: 2000,
		triggerTime: .25, triggerLevel: 7, searchTime: 1, gap: .25,
	}
	numbers := map[byte]struct {
		value     *float64
		low, high float64
	}{
		'b': {&v.bootTime, .1, 10}, 'N': {&v.noiseUp, .1, 10}, 'n': {&v.noiseDown, .001, .1}, 'r': {&v.noiseReduction, 0, 2},
		'f': {&v.measures, 5, 50}, 'm': {&v.duration, .01, 1}, 'M': {&v.smoothing, .1, 1}, 'T': {&v.triggerTime, .01, 1},
		't': {&v.triggerLevel, 0, 20}, 's': {&v.searchTime, .1, 4}, 'g': {&v.gap, .1, 1}, 'p': {&v.preTrigger, 0, 4},
	}
	frequencies := map[byte]struct {
		value *float64
		low   float64
	}{'h': {&v.highPass, 10}, 'l': {&v.lowPass, 1000}, 'H': {&v.highPassLifter, 10}, 'L': {&v.lowPassLift, 1000}}

	a := effect.Arguments{List: args}
	for {
		option, text := a.Option("b:N:n:r:f:m:M:h:l:H:L:T:t:s:g:p:")
		if option == 0 {
			return v, a.Finish()
		}
		if f, ok := frequencies[option]; ok {
			frequency, rest, err := effect.ParseFrequency(text)
			if err != nil || rest != "" || frequency < f.low {
				return nil, fmt.Errorf("the frequency %q for the option -%c is not correct", text, option)
			}
			*f.value = frequency
			continue
		}
		n := numbers[option]
		*n.value = a.Limited("value for -"+string(option), text, n.low, n.high)
	}
}

// Start implements [effect.Effect].
func (v *vad) Start(c *effect.Context) ([]effect.Processor, error) {
	c.Out.Length, c.Out.Precision = effect.UnknownLength, c.In.Precision
	rate, channels := c.In.Rate, c.In.Channels
	if rate > 1e7 {
		return nil, fmt.Errorf("a sample rate of %g Hz is too high", rate)
	}
	d := &voiceDetector{
		vad: v, channels: channels, period: int(rate/v.measures+.5) * channels,
		history: int(math.Ceil(v.searchTime * v.measures)), gapSize: int(float64(v.gap*v.measures) + .5),
		bootEnd: int(float64(v.bootTime*v.measures) - .5),
	}
	size := int(float64(rate*v.duration) + .5) // The length of the sound for a measurement.
	fftSize := 16
	for fftSize < size {
		fftSize *= 2
	}
	d.timer = size * channels
	d.samples = make([]int32, int(float64(v.preTrigger*rate)+.5)*channels+d.history*d.period+size*channels)

	position := func(frequency float64) int { return int(float64(frequency/rate*float64(fftSize)) + .5) }
	d.start, d.end = max(position(v.highPass), 1), min(position(v.lowPass), fftSize/2)
	d.cepstrumStart = int(math.Ceil(rate * .5 / v.lowPassLift))
	d.cepstrumEnd = min(int(rate*.5/v.highPassLifter), fftSize/4)
	if d.cepstrumEnd <= d.cepstrumStart || d.end <= d.start {
		return nil, errors.New("the sample rate is too low for the limits of the frequencies")
	}
	d.window = scaledHann(size, 2./effect.Scale/math.Sqrt(float64(size)))
	d.cepstrumWindow = scaledHann(d.end-d.start, 2/math.Sqrt(float64(d.end-d.start)))
	d.fft, d.cepstrumFFT = dsp.NewFFT(fftSize), dsp.NewFFT(fftSize/2)

	decay := func(time float64) float64 { return libm.Exp(-1 / float64(time*v.measures)) }
	d.noiseUpDecay, d.noiseDownDecay = decay(v.noiseUp), decay(v.noiseDown)
	d.spectrumDecay, d.triggerDecay = decay(v.smoothing), decay(v.triggerTime)
	d.voices = make([]voice, channels)
	for i := range d.voices {
		d.voices[i] = voice{
			work: make([]float64, fftSize), spectrum: make([]float64, d.end), noise: make([]float64, d.end),
			results: make([]float64, d.history),
		}
	}
	return effect.Together(d), nil
}

// scaledHann returns a Hann window.
//
// Parameters:
//   - size: the number of values.
//   - scale: the maximum value.
func scaledHann(size int, scale float64) []float64 {
	w := make([]float64, size)
	for i := range w {
		w[i] = scale
	}
	dsp.Hann(w)
	return w
}

// voice has the state of the measurement for one channel.
type voice struct {
	work            []float64
	spectrum, noise []float64
	results         []float64 // The last results.
	mean            float64   // The mean of the results.
}

// voiceDetector is the processor for the effect "vad". It keeps the last samples until it finds speech.
type voiceDetector struct {
	*vad
	channels int
	voices   []voice

	samples   []int32 // The last samples of all channels, in a ring.
	place     int     // The position for the next sample. After the start of the speech, the position to read.
	triggered bool    // The processor found speech.
	flushed   int     // The number of samples in the ring that are not necessary, or that are in the output.

	timer   int // The number of samples until the next measurement.
	period  int // The number of samples between measurements.
	history int // The number of results to keep for each channel.
	result  int // The position for the next result.
	gapSize int // The maximum gap in the speech, as a number of results.
	boot    int // The number of measurements at the start, or -1 after the first estimate of the noise.
	bootEnd int

	fft, cepstrumFFT             *dsp.FFT
	window, cepstrumWindow       []float64
	start, end                   int // The limits of the spectrum.
	cepstrumStart, cepstrumEnd   int
	noiseUpDecay, noiseDownDecay float64
	spectrumDecay, triggerDecay  float64
}

// Flow implements [effect.Processor].
func (d *voiceDetector) Flow(in, out []int32) (read, written int, err error) {
	for read < len(in) && !d.triggered {
		d.timer -= d.channels
		flush := 0
		for i := range d.voices {
			d.samples[d.place] = in[read]
			d.place++
			read++
			if d.timer > 0 {
				continue
			}
			v := &d.voices[i]
			result := d.measure(v, d.place-len(d.window)*d.channels)
			v.results[d.result] = result
			v.mean = float64(v.mean*d.triggerDecay) + float64(result*(1-d.triggerDecay))
			d.triggered = d.triggered || v.mean >= d.triggerLevel
			// SoX compares the state 1 with the level, thus it searches for the start only if the level is not more than 1.
			if d.triggered && d.triggerLevel <= 1 {
				flush = min(max(d.search(v), flush), d.history)
			}
		}
		if d.place == len(d.samples) {
			d.place = 0
		}
		if d.timer > 0 {
			continue
		}
		d.timer = d.period
		d.result = (d.result + 1) % d.history
		if d.boot == d.bootEnd {
			d.boot = -1
		} else if d.boot >= 0 {
			d.boot++
		}
		if d.triggered {
			d.flushed = (d.history - flush) * d.period
			d.place = (d.place + d.flushed) % len(d.samples)
		}
	}
	if !d.triggered {
		return read, 0, nil
	}
	written = d.flush(out)
	if d.flushed == len(d.samples) {
		n := copy(out[written:], in[read:])
		read, written = read+n, written+n
	}
	return read, written, nil
}

// flush writes samples from the ring and returns their number.
//
// Parameters:
//   - out: the destination.
func (d *voiceDetector) flush(out []int32) (written int) {
	for d.flushed < len(d.samples) && written < len(out) {
		n := min(len(d.samples)-d.flushed, len(d.samples)-d.place)
		n = copy(out[written:], d.samples[d.place:][:n])
		written += n
		d.flushed += n
		if d.place += n; d.place == len(d.samples) {
			d.place = 0
		}
	}
	return written
}

// Drain implements [effect.Drainer].
func (d *voiceDetector) Drain(out []int32) (int, error) {
	if !d.triggered {
		return 0, nil
	}
	return d.flush(out), nil
}

// search returns the number of results from the start of the speech to now.
//
// Parameters:
//   - v: the channel.
func (d *voiceDetector) search(v *voice) int {
	n := d.history
	last, silent := n, n // The oldest result that is speech, and the silent result before it.
	for age, k := 0, d.result; age < n; age, k = age+1, (k+n-1)%n {
		if v.results[k] >= d.triggerLevel && age <= last+d.gapSize {
			last, silent = age, age
		} else if v.results[k] == 0 && last >= silent {
			silent = age
		}
	}
	return silent
}

// measure returns a value for the quantity of speech in the last samples.
//
// Parameters:
//   - v: the channel.
//   - from: the position of the first sample in the ring. It can be negative.
func (d *voiceDetector) measure(v *voice, from int) float64 {
	if from < 0 {
		from += len(d.samples)
	}
	for i, w := range d.window {
		v.work[i] = float64(float64(d.samples[from]) * w)
		if from += d.channels; from >= len(d.samples) {
			from -= len(d.samples)
		}
	}
	clear(v.work[len(d.window):])
	d.fft.Real(v.work)

	clear(v.work[:d.start])
	for i := d.start; i < d.end; i++ {
		re, im := v.work[2*i], v.work[2*i+1]
		level := math.Sqrt(float64(re*re) + float64(im*im))
		keep := d.spectrumDecay
		if d.boot >= 0 {
			keep = float64(d.boot) / float64(1+d.boot)
		}
		v.spectrum[i] = float64(v.spectrum[i]*keep) + float64(level*(1-keep))
		power := float64(v.spectrum[i] * v.spectrum[i])
		switch {
		case d.boot >= 0:
			keep = 0
		case power > v.noise[i]:
			keep = d.noiseUpDecay
		default:
			keep = d.noiseDownDecay
		}
		v.noise[i] = float64(v.noise[i]*keep) + float64(power*(1-keep))
		v.work[i] = math.Sqrt(max(0, power-float64(d.noiseReduction*v.noise[i]))) * d.cepstrumWindow[i-d.start]
	}
	half := v.work[:len(v.work)/2]
	clear(half[d.end:])
	d.cepstrumFFT.Real(half)
	sum := 0.
	for i := d.cepstrumStart; i < d.cepstrumEnd; i++ {
		sum += float64(half[2*i]*half[2*i]) + float64(half[2*i+1]*half[2*i+1])
	}
	return max(0, 21+math.Log(sum/float64(d.cepstrumEnd-d.cepstrumStart)))
}
