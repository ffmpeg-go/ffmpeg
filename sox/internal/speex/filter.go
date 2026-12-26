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

// filter calculates the gain for each frequency. The gain is low if the frequency probably has only noise.
//
// All lists have a value for each frequency, and then a value for each band. "Signal" is the sound without the noise.
//
// Refer to Y. Ephraim and D. Malah, "Speech enhancement using minimum mean-square error short-time spectral amplitude
// estimator", IEEE Transactions on Acoustics, Speech and Signal Processing, 1984.
type filter struct {
	bank  *bank
	floor float32 // The minimum gain for the power of the noise.

	old       []float32 // The power of the signal in the previous frame.
	expected  []float32 // The expected ratio of the signal to the noise.
	measured  []float32 // The ratio of the signal to the noise in this frame.
	smooth    []float32 // The mean of the expected ratio.
	gain      []float32 // The gain if the frequency has a signal.
	noiseGain []float32 // The gain if the frequency has only noise.
	result    []float32 // The gain that agrees with the probability of a signal.
}

// newFilter returns a filter.
//
// Parameters:
//   - b: the bands.
//   - n: the number of frequencies.
//   - attenuation: the maximum attenuation of the noise in dB.
func newFilter(b *bank, n, attenuation int) filter {
	list := func() []float32 { return make([]float32, n+bandCount) }
	const neper = float32(.2302585) // The natural logarithm of 1 dB of power.
	return filter{
		bank: b, floor: float32(libm.Exp(float64(float32(-attenuation) * neper))),
		old: list(), expected: list(), measured: list(), smooth: list(), gain: list(), noiseGain: list(), result: list(),
	}
}

// update calculates the gains for a frame. It returns the probability that the frame contains speech.
//
// Parameters:
//   - power: the power of the sound.
//   - noise: the power of the noise.
//   - first: this is the first frame.
func (f *filter) update(power, noise []float32, first bool) (speech float32) {
	if first {
		copy(f.old, power)
	}
	n := len(power) - bandCount
	f.updateRatios(power, noise)

	var sum float32
	for _, v := range f.smooth[n:] {
		sum += v
	}
	speech = .1 + float32(.899*presence(sum/bandCount))
	f.updateBands(power, noise, n, speech)
	for _, list := range [][]float32{f.result, f.gain, f.noiseGain} {
		f.bank.spread(list[n:], list[:n])
	}
	f.updateFrequencies(power[:n])
	return speech
}

// updateRatios calculates the ratios of the signal to the noise.
//
// Parameters:
//   - power: the power of the sound.
//   - noise: the power of the noise.
func (f *filter) updateRatios(power, noise []float32) {
	for i, old := range f.old {
		total := 1 + noise[i]
		f.measured[i] = min(float32(power[i]/total)-1, 100)
		share := float32(old / (old + total))
		weight := .1 + float32(.89*float32(share*share))
		ratio := float32(weight*max(0, f.measured[i])) + float32((1-weight)*float32(old/total))
		f.expected[i] = min(ratio, 100)
	}

	// The mean of a frequency also contains the two adjacent frequencies.
	x, s := f.expected, f.smooth
	last := len(x) - bandCount - 1
	s[0] = float32(.7*s[0]) + float32(.3*x[0])
	for i := 1; i < last; i++ {
		s[i] = float32(.7*s[i]) + float32(.15*x[i]) + float32(.075*x[i-1]) + float32(.075*x[i+1])
	}
	for i := last; i < len(x); i++ {
		s[i] = float32(.7*s[i]) + float32(.3*x[i])
	}
}

// presence changes a ratio of the signal to the noise into the probability of a signal.
//
// Parameters:
//   - ratio: the ratio.
func presence(ratio float32) float32 { return 1 / (1 + .15/ratio) }

// updateBands calculates the gains of the bands. The list "result" gets the probability of a signal.
//
// Parameters:
//   - power: the power of the sound.
//   - noise: the power of the noise.
//   - n: the position of the first band in the lists.
//   - speech: the probability of speech in the frame.
func (f *filter) updateBands(power, noise []float32, n int, speech float32) {
	for i := n; i < len(power); i++ {
		noisy := math.Sqrt(float64(float32(f.floor * noise[i])))
		f.noiseGain[i] = float32(noisy / math.Sqrt(float64(1+noise[i])))

		var exponent float32
		f.gain[i], exponent = f.estimate(i)
		f.keep(i, power[i])
		absence := 1 - float32(speech*(.199+float32(.8*presence(f.smooth[i]))))
		odds := float32(absence/(1-absence)) * (1 + f.expected[i])
		f.result[i] = float32(1 / (1 + float64(float64(odds)*libm.FastExp(-float64(exponent)))))
	}
}

// updateFrequencies calculates the gains of the frequencies from the gains of the bands.
//
// Parameters:
//   - power: the power of the frequencies.
func (f *filter) updateFrequencies(power []float32) {
	for i, v := range power {
		gain, _ := f.estimate(i)
		if float32(.333*gain) > f.gain[i] {
			gain = 3 * f.gain[i] // It must be near the gain of the band.
		}
		f.gain[i] = gain
		f.keep(i, v)
		f.gain[i] = max(gain, f.noiseGain[i])

		p := f.result[i]
		root := float32(float64(float64(p)*math.Sqrt(float64(f.gain[i]))) + float64(float64(1-p)*math.Sqrt(float64(f.noiseGain[i]))))
		f.result[i] = root * root
	}
}

// keep saves the power of the signal for the subsequent frame.
//
// Parameters:
//   - i: the position in the lists.
//   - power: the power of the sound.
func (f *filter) keep(i int, power float32) {
	f.old[i] = float32(.2*f.old[i]) + float32(float32(.8*float32(f.gain[i]*f.gain[i]))*power)
}

// estimate returns the best gain for a signal, and the exponent of its probability.
//
// Parameters:
//   - i: the position in the lists.
func (f *filter) estimate(i int) (gain, exponent float32) {
	share := f.expected[i] / (f.expected[i] + 1)
	exponent = share * (1 + f.measured[i])
	return min(1, share*loudnessGain(exponent)), exponent
}

// hypergeometric has the values of the function in [loudnessGain] at intervals of 0.5, multiplied by the square root of x.
var hypergeometric = [21]float32{
	0.82157, 1.02017, 1.20461, 1.37534, 1.53363, 1.68092, 1.81865, 1.94811, 2.07038, 2.18638, 2.29688, 2.40255, 2.50391,
	2.60144, 2.69551, 2.78647, 2.87458, 2.96015, 3.04333, 3.12431, 3.20326,
}

// loudnessGain approximates the function gamma(1.25)^2 * M(-0.25; 1; -x) / sqrt(x). With this factor, the gain is the best one
// for the loudness, which is the square root of the amplitude.
//
// Parameters:
//   - x: the exponent of the probability of a signal.
func loudnessGain(x float32) float32 {
	x = float32(x) // The product must not become a part of the additions below.
	double := float32(2 * x)
	whole := float32(math.Floor(float64(double)))
	switch {
	case whole < 0:
		return 1
	case whole > 19:
		return float32(1 + .1296/float64(x))
	}
	rest, i := double-whole, int(whole)
	between := float32((1-rest)*hypergeometric[i]) + float32(rest*hypergeometric[i+1])
	return float32(float64(between) / math.Sqrt(float64(x+.0001)))
}
