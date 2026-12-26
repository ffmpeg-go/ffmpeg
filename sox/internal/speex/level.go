// Copyright (C) 2003 Epic Games (written by Jean-Marc Valin)
// Copyright (C) 2004-2006 Epic Games
//
// Redistribution and use in source and binary forms, with or without
// modification, are permitted provided that the following conditions are
// met:
//
// 1. Redistributions of source code must retain the above copyright notice,
// this list of conditions and the following disclaimer.
//
// 2. Redistributions in binary form must reproduce the above copyright
// notice, this list of conditions and the following disclaimer in the
// documentation and/or other materials provided with the distribution.
//
// 3. The name of the author may not be used to endorse or promote products
// derived from this software without specific prior written permission.
//
// THIS SOFTWARE IS PROVIDED BY THE AUTHOR ``AS IS'' AND ANY EXPRESS OR
// IMPLIED WARRANTIES, INCLUDING, BUT NOT LIMITED TO, THE IMPLIED WARRANTIES
// OF MERCHANTABILITY AND FITNESS FOR A PARTICULAR PURPOSE ARE
// DISCLAIMED. IN NO EVENT SHALL THE AUTHOR BE LIABLE FOR ANY DIRECT,
// INDIRECT, INCIDENTAL, SPECIAL, EXEMPLARY, OR CONSEQUENTIAL DAMAGES
// (INCLUDING, BUT NOT LIMITED TO, PROCUREMENT OF SUBSTITUTE GOODS OR
// SERVICES; LOSS OF USE, DATA, OR PROFITS; OR BUSINESS INTERRUPTION)
// HOWEVER CAUSED AND ON ANY THEORY OF LIABILITY, WHETHER IN CONTRACT,
// STRICT LIABILITY, OR TORT (INCLUDING NEGLIGENCE OR OTHERWISE) ARISING IN
// ANY WAY OUT OF THE USE OF THIS SOFTWARE, EVEN IF ADVISED OF THE
// POSSIBILITY OF SUCH DAMAGE.

// Ported to Go from libspeexdsp/preprocess.c in SpeexDSP 1.2.1.

package speex

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	loudnessExponent = 5      // The loudness is the amplitude to this power.
	amplitudeUnit    = .001   // The unit of the amplitude for the loudness.
	neperPerDecibel  = .11513 // The natural logarithm of 1 dB.
	largestPeak      = 28000  // The largest sample before the limiter operates.
	highestGain      = 30     // The highest gain.
	maximumRise      = 12.    // The gain increases by a maximum of 12 dB each second.
	maximumFall      = -40.   // The gain decreases by a maximum of 40 dB each second.
)

// levelControl slowly changes the gain, so that the speech has a given loudness.
type levelControl struct {
	target     float32 // The level of the output.
	weights    []float32
	rise, fall float32 // The maximum change of the gain for each frame.

	loudness float32 // The mean loudness of the speech.
	sum      float32 // The sum of the weights in the mean.
	previous float32 // The amplitude of the previous frame.
	gain     float32
	ceiling  float32 // The highest gain at the start of the sound. It increases while there is speech.
}

// newLevelControl returns a level control.
//
// Parameters:
//   - size: the number of samples in a frame, which is also the number of frequencies.
//   - rate: the sample rate.
//   - target: the level of the output.
func newLevelControl(size, rate int, target float32) *levelControl {
	change := func(speed float64) float32 {
		return float32(libm.Exp(float64(float32(neperPerDecibel)) * speed * float64(size) / float64(rate)))
	}
	c := &levelControl{
		target: target, weights: make([]float32, size), rise: change(maximumRise), fall: change(maximumFall),
		loudness: 1e-15, previous: 1, gain: 1, ceiling: 1,
	}
	// The ear is most sensitive near 3.8 kHz.
	for i := range c.weights {
		f := float32(float64(i) * .5 * float64(rate) / float64(size))
		line := .35 - float32(float32(.35*f)/16000)
		peak := float64(float32(.73)) * libm.Exp(float64(float32(float32(-.5*(f-3800))*(f-3800))/9e5))
		w := max(float32(float64(line)+float64(peak)), .01)
		c.weights[i] = w * w
	}
	return c
}

// update returns the gain for a frame.
//
// Parameters:
//   - power: the power of the frequencies.
//   - speech: the probability of speech in the frame.
//   - count: the number of frames until now.
func (c *levelControl) update(power []float32, speech float32, count int) float32 {
	sum := float32(1)
	unit := 2 * float32(len(power))
	for i := 2; i < len(power); i++ {
		sum += float32(float32(unit*power[i]) * c.weights[i])
	}
	amplitude := sqrt(sum)

	if speech > .3 {
		rate := float32(.03 * float64(speech) * float64(speech))
		loudness := libm.Pow(float64(float32(amplitudeUnit*amplitude)), loudnessExponent)
		c.loudness = float32(float64(float32((1-rate)*c.loudness)) + float64(float64(rate)*loudness))
		c.sum = float32((1-rate)*c.sum) + rate
		if c.ceiling < highestGain && count > 20 {
			c.ceiling *= 1 + float32(float32(.1*speech)*speech)
		}
	}

	mean := libm.Pow(float64(c.loudness)/(1e-4+float64(c.sum)), float64(float32(-1./loudnessExponent)))
	gain := float32(float64(float32(amplitudeUnit*c.target)) * mean)
	if speech > .5 && count > 20 || gain < c.gain {
		gain = min(gain, c.rise*c.gain)
		if amplitude < 10*c.previous {
			gain = max(gain, c.fall*c.gain)
		}
		c.gain = min(gain, highestGain, c.ceiling)
	}
	c.previous = amplitude
	return c.gain
}

// limit decreases the level of a signal with a large peak.
//
// Parameters:
//   - signal: the signal.
func (c *levelControl) limit(signal []float32) {
	var peak float32
	for _, v := range signal {
		if v = float32(math.Abs(float64(v))); v > peak { // This is faster than max.
			peak = v
		}
	}
	if peak > largestPeak {
		scale(signal, largestPeak/peak)
	}
}
