// the filter arnndn, which removes noise from speech
//
// Copyright (c) 2018 Gregor Richards
// Copyright (c) 2017 Mozilla
// Copyright (c) 2005-2009 Xiph.Org Foundation
// Copyright (c) 2007-2008 CSIRO
// Copyright (c) 2008-2011 Octasic Inc.
// Copyright (c) Jean-Marc Valin
// Copyright (c) 2019 Paul B Mahol
//
// Redistribution and use in source and binary forms, with or without
// modification, are permitted provided that the following conditions
// are met:
//
// - Redistributions of source code must retain the above copyright
//   notice, this list of conditions and the following disclaimer.
//
// - Redistributions in binary form must reproduce the above copyright
//   notice, this list of conditions and the following disclaimer in the
//   documentation and/or other materials provided with the distribution.
//
// THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS
// ``AS IS'' AND ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT
// LIMITED TO, THE IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR
// A PARTICULAR PURPOSE ARE DISCLAIMED.  IN NO EVENT SHALL THE FOUNDATION OR
// CONTRIBUTORS BE LIABLE FOR ANY DIRECT, INDIRECT, INCIDENTAL, SPECIAL,
// EXEMPLARY, OR CONSEQUENTIAL DAMAGES (INCLUDING, BUT NOT LIMITED TO,
// PROCUREMENT OF SUBSTITUTE GOODS OR SERVICES; LOSS OF USE, DATA, OR
// PROFITS; OR BUSINESS INTERRUPTION) HOWEVER CAUSED AND ON ANY THEORY OF
// LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY, OR TORT (INCLUDING
// NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE OF THIS
// SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.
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

// Ported to Go from libavfilter/af_arnndn.c in FFmpeg 9.1.

package sound

import (
	"errors"
	"math"
	"os"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	voiceBlock    = 480                            // The number of samples in a frame, which is 10 ms.
	voiceWindow   = 2 * voiceBlock                 // The number of samples in a transform.
	voiceBands    = 22                             // The number of ranges of frequencies.
	voiceMemory   = 8                              // The number of blocks for the measurement of the changes.
	voiceDeltas   = 6                              // The number of bands for the measurement of the changes.
	voiceFeatures = voiceBands + 3*voiceDeltas + 2 // The number of inputs of the network.
	shortestPitch = 60                             // The shortest period of a voice in samples.
	longestPitch  = 768                            // The longest period of a voice in samples.
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "arnndn", Description: "Reduce noise from speech using Recurrent Neural Networks.", Options: []string{"model", "mix"},
		Aliases: map[string]string{"m": "model"}, Inputs: avfilter.AudioPads, Outputs: avfilter.AudioPads, Timeline: avfilter.InternalTimeline,
		New: newNeuralDenoiser,
	})
}

// voiceTables has the constant tables of the filter arnndn.
var voiceTables = func() (t struct {
	window    [voiceWindow]float32
	cosines   [voiceBands][voiceBands]float32 // The factors of the discrete cosine transform.
	bands     [100 << 2]int                   // The band before each frequency.
	fractions [100 << 2]float32               // The position of each frequency between its band and the next one.
}) {
	for i := range voiceBlock {
		s := libm.Sin(float64(0.5*math.Pi*(float64(i)+0.5)) / voiceBlock)
		t.window[i] = float32(libm.Sin(float64(0.5 * math.Pi * s * s)))
		t.window[voiceWindow-1-i] = t.window[i]
	}
	root := mathOf[float32]().sqrt
	for i := range t.cosines {
		for j := range t.cosines[i] {
			t.cosines[i][j] = libm.Cos32(float32(float64((float32(j)+0.5)*float32(i)) * math.Pi / voiceBands))
			if i == 0 {
				t.cosines[i][j] *= root(0.5)
			}
		}
	}
	limits := [voiceBands]int{0, 1, 2, 3, 4, 5, 6, 7, 8, 10, 12, 14, 16, 20, 24, 28, 34, 40, 48, 60, 78, 100}
	for band, start := range limits[:voiceBands-1] {
		start *= 4
		size := 4*limits[band+1] - start
		for i := range size {
			t.bands[start+i], t.fractions[start+i] = band, float32(i)/float32(size)
		}
	}
	return t
}()

// neuralDenoiser is the filter arnndn. A neural network finds the gain of each range of frequencies.
type neuralDenoiser struct {
	context          *avfilter.Context
	network          *voiceNetwork
	mix              float32 // The quantity of the new sound in the output. If it is negative, the output is the noise.
	forward, inverse *tx.Transform[float32]
	channels         []*voiceChannel
}

// newNeuralDenoiser makes the filter.
//
// Parameters:
//   - c: the filter.
//   - o: the options.
func newNeuralDenoiser(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	d := &neuralDenoiser{context: c, mix: single(o, "mix", 1, -1, 1)}
	name := o.String("model", "")
	if name == "" {
		return nil, errors.New("the option model is necessary")
	}
	data, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	if d.network, err = newVoiceNetwork(data, voiceFeatures, voiceBands); err != nil {
		return nil, err
	}
	d.forward, d.inverse, err = newTransforms(tx.FFT, voiceWindow, 1)
	return d, err
}

// Negotiate implements [avfilter.Negotiator].
func (d *neuralDenoiser) Negotiate() error {
	d.context.SetCommon(avfilter.Formats{SampleFormats: avfilter.NewList(avutil.SampleFloatPlanar), Layouts: avfilter.AnyLayout(), Rates: avfilter.NewList(48000)})
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (d *neuralDenoiser) ConfigureInput(in *avfilter.Link) error {
	d.channels = make([]*voiceChannel, in.Layout.Channels)
	for i := range d.channels {
		d.channels[i] = &voiceChannel{neuralDenoiser: d, state: newVoiceState(d.network)}
	}
	return nil
}

// Activate implements [avfilter.Activator].
func (d *neuralDenoiser) Activate() error {
	c := d.context
	if c.StopIfClosed() {
		return nil
	}
	in, out := c.Inputs[0], c.Outputs[0]
	if frame := in.NextSamples(voiceBlock, voiceBlock); frame != nil {
		defer frame.Release()
		result := out.NewAudioFrame(voiceBlock)
		result.CopyProperties(frame)
		for i, channel := range d.channels {
			var samples [voiceBlock]float32
			copy(samples[:], avutil.View[float32](frame.Data[i])[:frame.Samples])
			channel.filter((*[voiceBlock]float32)(avutil.View[float32](result.Data[i])), &samples)
		}
		return out.Push(result)
	}
	if status, pts := in.Status(); status != nil {
		out.Finish(status, avutil.RescaleTime(pts, in.TimeBase, out.TimeBase))
		return nil
	}
	return c.ForwardRequest()
}

// voiceSpectrum has the positive frequencies of a block.
type voiceSpectrum [voiceBlock + 1]tx.Complex[float32]

// bandValues has a number for each range of frequencies.
type bandValues [voiceBands]float32

// voiceChannel is the state of a channel.
type voiceChannel struct {
	*neuralDenoiser
	state           *voiceState
	input           [voiceBlock]float32 // The previous block of the input.
	filtered        [voiceBlock]float32 // The previous block after the high-pass filter.
	overlap         [voiceBlock]float32 // The second half of the previous result.
	highPass        [2]float32          // The state of the high-pass filter.
	pitchSamples    [longestPitch + voiceWindow]float32
	cepstrum        [voiceMemory]bandValues
	cepstrumIndex   int
	period          int     // The period of the voice in the previous block.
	strength        float32 // The strength of the voice in the previous block.
	gains           bandValues
	spectrum, pitch voiceSpectrum
	buffer, result  [voiceWindow]tx.Complex[float32]
}

// filter calculates a block of the output. The delay is one block.
//
// Parameters:
//   - out: the output.
//   - in: the input.
func (v *voiceChannel) filter(out, in *[voiceBlock]float32) {
	var samples [voiceBlock]float32
	for i, x := range in {
		y := x + v.highPass[0]
		v.highPass[0] = v.highPass[1] + (float32(-2*x) - float32(-1.99599*y))
		v.highPass[1] = x - float32(0.99600*y)
		samples[i] = y
	}
	var features [voiceFeatures]float32
	var levels, pitchLevels, similarity bandValues
	if v.measure(&features, &levels, &pitchLevels, &similarity, &samples) && !v.context.Disabled {
		var gains bandValues
		v.state.gains(gains[:], features[:])
		v.addPitch(&levels, &pitchLevels, &similarity, &gains)
		for i, g := range gains {
			gains[i] = max(g, 0.6*v.gains[i])
		}
		v.gains = gains
		v.spectrum.scale(&gains)
	}
	v.synthesize(out)
	fresh := 1 - max(v.mix, 0)
	for i := range out {
		out[i] = float32(out[i]*v.mix) + float32(v.input[i]*fresh)
	}
	v.input = *in
}

// analyze calculates the spectrum of samples.
//
// Parameters:
//   - out: the spectrum.
//   - samples: the samples.
func (v *voiceChannel) analyze(out *voiceSpectrum, samples *[voiceWindow]float32) {
	for i, x := range samples {
		v.buffer[i] = tx.Complex[float32]{Re: x * voiceTables.window[i]}
	}
	v.forward.Complex(v.result[:], v.buffer[:], 1)
	copy(out[:], v.result[:])
}

// synthesize calculates the samples from the spectrum.
//
// Parameters:
//   - out: the samples.
func (v *voiceChannel) synthesize(out *[voiceBlock]float32) {
	copy(v.buffer[:], v.spectrum[:])
	for i := len(v.spectrum); i < voiceWindow; i++ {
		z := v.buffer[voiceWindow-i]
		v.buffer[i] = tx.Complex[float32]{Re: z.Re, Im: -z.Im}
	}
	v.inverse.Complex(v.result[:], v.buffer[:], 1)
	for i := range out {
		out[i] = float32(v.result[i].Re/voiceWindow*voiceTables.window[i]) + v.overlap[i]
		v.overlap[i] = v.result[voiceBlock+i].Re / voiceWindow * voiceTables.window[voiceBlock+i]
	}
}

// bandSimilarity returns the similarity of two spectra for each band. For two equal spectra, this is the energy.
//
// Parameters:
//   - a, b: the spectra.
func bandSimilarity(a, b *voiceSpectrum) (out bandValues) {
	for i, band := range voiceTables.bands {
		product := float32(a[i].Re*b[i].Re) + float32(a[i].Im*b[i].Im)
		fraction := voiceTables.fractions[i]
		out[band] += float32((1 - fraction) * product)
		out[band+1] += float32(fraction * product)
	}
	out[0] *= 2
	out[voiceBands-1] *= 2
	return out
}

// between returns the value for a frequency. It is on the line between the values of two bands.
//
// Parameters:
//   - i: the index of the frequency.
func (b *bandValues) between(i int) float32 {
	band, fraction := voiceTables.bands[i], voiceTables.fractions[i]
	return float32((1-fraction)*b[band]) + float32(fraction*b[band+1])
}

// scale multiplies a spectrum by gains. It removes the frequencies after the last band.
//
// Parameters:
//   - gains: the gain of each band.
func (s *voiceSpectrum) scale(gains *bandValues) {
	for i := range voiceTables.bands {
		s[i] = scaled(s[i], gains.between(i))
	}
	clear(s[len(voiceTables.bands):])
}

// cosineTransform returns the discrete cosine transform.
//
// Parameters:
//   - in: the values.
func cosineTransform(in *bandValues) (out bandValues) {
	for i := range out {
		sum := float32(0)
		for j, x := range in {
			sum += float32(x * voiceTables.cosines[i][j])
		}
		out[i] = sum * mathOf[float32]().sqrt(2./voiceBands)
	}
	return out
}

// measure calculates the inputs of the network. It returns false if the block is silent.
//
// Parameters:
//   - features: the inputs of the network.
//   - levels: the energy of each band.
//   - pitchLevels: the energy of each band for the samples one period before the block.
//   - similarity: the similarity of the block and the samples one period before it.
//   - samples: the block.
func (v *voiceChannel) measure(features *[voiceFeatures]float32, levels, pitchLevels, similarity *bandValues, samples *[voiceBlock]float32) bool {
	var block [voiceWindow]float32
	copy(block[copy(block[:], v.filtered[:]):], samples[:])
	v.filtered = *samples
	v.analyze(&v.spectrum, &block)
	*levels = bandSimilarity(&v.spectrum, &v.spectrum)

	copy(v.pitchSamples[copy(v.pitchSamples[:], v.pitchSamples[voiceBlock:]):], samples[:])
	v.period, v.strength = findPitch(&v.pitchSamples, v.period, v.strength)
	copy(block[:], v.pitchSamples[longestPitch-v.period:])
	v.analyze(&v.pitch, &block)
	*pitchLevels, *similarity = bandSimilarity(&v.pitch, &v.pitch), bandSimilarity(&v.spectrum, &v.pitch)
	root := mathOf[float32]().sqrt
	for i := range similarity {
		similarity[i] /= root(0.001 + float32(levels[i]*pitchLevels[i]))
	}
	// The features are the sums and the changes of the spectrum, the voice, the period, and the variability.
	const changes, bends, voice = voiceBands, voiceBands + voiceDeltas, voiceBands + 2*voiceDeltas
	coefficients := cosineTransform(similarity)
	copy(features[voice:voice+voiceDeltas], coefficients[:])
	features[voice] = float32(float64(features[voice]) - 1.3)
	features[voice+1] = float32(float64(features[voice+1]) - 0.9)
	features[voice+voiceDeltas] = float32(0.01 * float64(v.period-300))

	var logarithms bandValues
	largest, follow, energy := float32(-2), float32(-2), float32(0)
	for i, level := range levels {
		lowest := float64(follow) - 1.5
		logarithms[i] = float32(max(float64(largest-7), lowest, float64(libm.Log1032(0.01+level))))
		largest = max(largest, logarithms[i])
		follow = float32(max(lowest, float64(logarithms[i])))
		energy += level
	}
	if energy < 0.04 {
		return false
	}
	coefficients = cosineTransform(&logarithms)
	coefficients[0] -= 12
	coefficients[1] -= 4
	copy(features[:], coefficients[:])
	before := func(count int) *bandValues { return &v.cepstrum[(v.cepstrumIndex+voiceMemory-count)%voiceMemory] }
	last, second := before(1), before(2)
	*before(0) = coefficients
	for i, x := range coefficients[:voiceDeltas] {
		features[i] = x + last[i] + second[i]
		features[changes+i] = x - second[i]
		features[bends+i] = x - float32(2*last[i]) + second[i]
	}
	v.cepstrumIndex = (v.cepstrumIndex + 1) % voiceMemory
	features[voiceFeatures-1] = float32(float64(v.variability()/voiceMemory) - 2.1)
	return true
}

// variability returns the sum of the smallest distances between the last spectra.
func (v *voiceChannel) variability() (sum float32) {
	var smallest [voiceMemory]float32
	for i := range smallest {
		smallest[i] = 1e15
	}
	for i := range v.cepstrum {
		for j := range i {
			sum := float32(0)
			for k, x := range v.cepstrum[i] {
				sum += square(x - v.cepstrum[j][k])
			}
			smallest[i], smallest[j] = min(smallest[i], sum), min(smallest[j], sum)
		}
	}
	for _, x := range smallest {
		sum += x
	}
	return sum
}

// addPitch adds the samples one period before the block to the spectrum. This makes the harmonics of a voice louder.
//
// Parameters:
//   - levels, pitchLevels, similarity: refer to [voiceChannel.measure].
//   - gains: the gains from the network.
func (v *voiceChannel) addPitch(levels, pitchLevels, similarity, gains *bandValues) {
	root := mathOf[float32]().sqrt
	var factors bandValues
	for i, s := range similarity {
		factor := float32(1)
		if !(s > gains[i]) {
			s, g := square(s), square(gains[i])
			factor = float32(float64(float32(s*(1-g))) / (0.001 + float64(float32(g*(1-s)))))
		}
		factors[i] = root(limited(factor, 0, 1)) * root(float32(float64(levels[i])/(1e-8+float64(pitchLevels[i]))))
	}
	for i := range voiceTables.bands {
		factor := factors.between(i)
		v.spectrum[i].Re += float32(factor * v.pitch[i].Re)
		v.spectrum[i].Im += float32(factor * v.pitch[i].Im)
	}
	for i, level := range bandSimilarity(&v.spectrum, &v.spectrum) {
		factors[i] = root(float32(float64(levels[i]) / (1e-8 + float64(level))))
	}
	v.spectrum.scale(&factors)
}

// findPitch returns the period and the strength of a voice.
//
// Parameters:
//   - samples: the last samples.
//   - period, strength: the results for the previous block.
func findPitch(samples *[longestPitch + voiceWindow]float32, period int, strength float32) (int, float32) {
	half := reduceForPitch(samples)
	found := longestPitch - searchPitch(half[longestPitch/2:], half, voiceWindow, longestPitch-3*shortestPitch)
	return removeMultiples(half, found, period, strength)
}

// reduceForPitch returns the samples with half of the sample rate. A filter with a linear prediction makes their spectrum flat.
//
// Parameters:
//   - samples: the samples.
func reduceForPitch(samples *[longestPitch + voiceWindow]float32) []float32 {
	const order = 4
	out := make([]float32, len(samples)/2)
	out[0] = 0.5 * (float32(0.5*samples[1]) + samples[0])
	for i := 1; i < len(out); i++ {
		out[i] = 0.5 * (float32(0.5*(samples[2*i-1]+samples[2*i+1])) + samples[2*i])
	}
	var sums [order + 1]float32
	for i := range sums {
		early, late := float32(0), float32(0) // FFmpeg adds the last products separately.
		for j, x := range out[:len(out)-order] {
			early += float32(x * out[i+j])
		}
		for j := len(out) - order + i; j < len(out); j++ {
			late += float32(out[j] * out[j-i])
		}
		sums[i] = early + late
	}
	sums[0] *= 1.0001
	for i := 1; i < len(sums); i++ {
		factor := float32(0.008 * float32(i))
		sums[i] -= float32(sums[i] * factor * factor)
	}
	weights := predictionWeights(sums)
	factor := float32(1)
	for i := range weights {
		factor *= 0.9
		weights[i] *= factor
	}
	// The second filter has a zero.
	filter := [order + 1]float32{weights[0] + 0.8, 0, 0, 0, 0.8 * weights[3]}
	for i := 1; i < order; i++ {
		filter[i] = weights[i] + float32(0.8*weights[i-1])
	}
	var past [order + 1]float32
	for i, x := range out {
		sum := x
		for j, w := range filter {
			sum += float32(w * past[j])
		}
		past = [order + 1]float32{x, past[0], past[1], past[2], past[3]}
		out[i] = sum
	}
	return out
}

// predictionWeights returns the coefficients of a linear prediction.
//
// Parameters:
//   - sums: the autocorrelation of the samples.
func predictionWeights(sums [5]float32) (weights [4]float32) {
	rest := sums[0]
	if rest == 0 {
		return weights
	}
	for i := range weights {
		sum := float32(0)
		for j, w := range weights[:i] {
			sum += float32(w * sums[i-j])
		}
		reflection := -(sum + sums[i+1]) / rest
		weights[i] = reflection
		for j := range (i + 1) / 2 {
			a, b := weights[j], weights[i-1-j]
			weights[j], weights[i-1-j] = a+float32(reflection*b), b+float32(reflection*a)
		}
		rest -= float32(reflection * reflection * rest)
		if rest < float32(0.001*sums[0]) {
			break
		}
	}
	return weights
}

// searchPitch returns the position where the past samples are most similar to the present samples.
//
// Parameters:
//   - now: the present samples, with half of the sample rate.
//   - past: the past samples, with half of the sample rate.
//   - length: the number of samples to compare, with the full sample rate.
//   - most: the largest position, with the full sample rate.
func searchPitch(now, past []float32, length, most int) int {
	// The first search uses a quarter of the sample rate.
	reducedPast := make([]float32, (length+most)/4)
	for i := range reducedPast {
		reducedPast[i] = past[2*i]
	}
	similar := make([]float32, most/2)
	for i := range length / 4 {
		audiodsp.MulAdd.Best(similar[:most/4], reducedPast[i:][:most/4], now[2*i])
	}
	first := bestPositions(similar[:most/4], reducedPast, length/4)

	// The second search examines the positions near the two best results.
	for i := range similar {
		similar[i] = 0
		if min(distance(i, 2*first[0]), distance(i, 2*first[1])) <= 2 {
			similar[i] = max(-1, innerProduct(now[:length/2], past[i:]))
		}
	}
	best := bestPositions(similar, past, length/2)[0]
	if best == 0 || best >= len(similar)-1 {
		return 2 * best
	}
	return 2*best - peakOffset(similar[best-1], similar[best], similar[best+1])
}

// distance returns the difference between two positions without its sign.
//
// Parameters:
//   - a, b: the positions.
func distance(a, b int) int { return max(a-b, b-a) }

// peakOffset returns 1 if the peak is nearer to the last value, -1 if it is nearer to the first value, or 0.
//
// Parameters:
//   - before, peak, after: three adjacent values.
func peakOffset(before, peak, after float32) int {
	switch {
	case after-before > float32(0.7*(peak-before)):
		return 1
	case before-after > float32(0.7*(peak-after)):
		return -1
	}
	return 0
}

// innerProduct returns the sum of the products of two lists.
//
// Parameters:
//   - a, b: the lists. The second one can be longer.
func innerProduct(a, b []float32) (sum float32) {
	b = b[:len(a)]
	for i, x := range a {
		sum += float32(x * b[i])
	}
	return sum
}

// bestPositions returns the two positions with the largest similarity relative to the energy.
//
// Parameters:
//   - similar: the similarity for each position.
//   - samples: the samples.
//   - length: the number of samples for each position.
func bestPositions(similar, samples []float32, length int) [2]int {
	positions, numerators, energies := [2]int{0, 1}, [2]float32{-1, -1}, [2]float32{}
	energy := float32(1)
	for _, x := range samples[:length] {
		energy += square(x)
	}
	for i, v := range similar {
		if v > 0 {
			numerator := square(v * 1e-12) // The factor prevents an overflow.
			better := func(j int) bool { return float32(numerator*energies[j]) > float32(numerators[j]*energy) }
			if better(1) {
				j := 1
				if better(0) {
					j, positions[1], numerators[1], energies[1] = 0, positions[0], numerators[0], energies[0]
				}
				positions[j], numerators[j], energies[j] = i, numerator, energy
			}
		}
		energy = max(1, energy+(square(samples[i+length])-square(samples[i])))
	}
	return positions
}

// secondFactors has a second multiple of each short period. A voice must also be similar at this multiple.
var secondFactors = [16]int{0, 0, 3, 2, 3, 2, 5, 2, 3, 2, 3, 2, 5, 2, 3, 2}

// removeMultiples returns the shortest period that is probable, and the strength of the voice.
//
// Parameters:
//   - half: the samples with half of the sample rate.
//   - found: the period from the search. It can be a multiple of the correct period.
//   - previous, strength: the results for the previous block.
func removeMultiples(half []float32, found, previous int, strength float32) (int, float32) {
	const longest, shortest, length = longestPitch / 2, shortestPitch / 2, voiceWindow / 2
	start := min(found/2, longest-1)
	previous /= 2
	now := half[longest:][:length]
	similarity := func(period int) float32 { return innerProduct(now, half[longest-period:]) }
	// energies has the energy of the samples for each period.
	var energies [longest + 1]float32
	energy := innerProduct(now, now)
	energies[0] = energy
	running := energy
	for i := 1; i <= longest; i++ {
		running = running + square(half[longest-i]) - square(half[longest+length-i])
		energies[i] = max(0, running)
	}
	gain := func(similarity, other float32) float32 {
		return similarity / mathOf[float32]().sqrt(1+float32(energy*other))
	}
	period, bestSimilarity, bestEnergy := start, similarity(start), energies[start]
	first := gain(bestSimilarity, bestEnergy)
	best := first
	for k := 2; k <= 15; k++ {
		short := (2*start + k) / (2 * k)
		if short < shortest {
			break
		}
		second := (2*secondFactors[k]*start + k) / (2 * k)
		if k == 2 {
			if second = start + short; second > longest {
				second = start
			}
		}
		common := 0.5 * (similarity(short) + similarity(second))
		other := 0.5 * (energies[short] + energies[second])
		// A period that is similar to the previous one does not have to be as good.
		bonus := float32(0)
		if change := distance(short, previous); change <= 1 {
			bonus = strength
		} else if change <= 2 && 5*k*k < start {
			bonus = strength * 0.5
		}
		limit := max(0.3, float32(0.7*first)-bonus)
		if short < 3*shortest {
			limit = max(0.4, float32(0.85*first)-bonus)
		}
		if g := gain(common, other); g > limit {
			period, bestSimilarity, bestEnergy, best = short, common, other, g
		}
	}
	bestSimilarity = max(0, bestSimilarity)
	result := float32(1)
	if bestEnergy > bestSimilarity {
		result = bestSimilarity / (bestEnergy + 1)
	}
	offset := peakOffset(similarity(period-1), similarity(period), similarity(period+1))
	return max(2*period+offset, shortestPitch), min(result, best)
}
