// AMR wideband decoder
// Copyright (c) 2010 Marcelo Galvao Povoa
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

// Ported to Go from libavcodec/amrwbdec.c in FFmpeg 9.1.

package amr

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/celp"
	"github.com/avsuite-go/ffmpeg/internal/lfg"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// These are the modes of a frame. The names of the speech modes contain the bit rate.
const (
	wide660 = iota
	wide885
	wide1265
	wide1425
	wide1585
	wide1825
	wide1985
	wide2305
	wide2385
	wideNoise
	wideLost = 14
)

const (
	wideOrder    = 16 // The number of filter coefficients for the low band, which has 12800 samples in a second.
	highOrder    = 20 // The largest number of filter coefficients for the high band.
	wideSubframe = 64
	highSubframe = 80 // The number of samples in a subframe with 16000 samples in a second.
	leastWideLag = 34
	mostWideLag  = 231
	widePast     = mostWideLag + wideOrder + 1

	isfUnit       = 1.0 / 32768 // The unit of the tables.
	wideGap       = 128.0 / 32768
	wideEnergy    = 30 // The mean energy in dB.
	firTaps       = 30
	upsamplePast  = 24
	upsampleDelay = 12
)

// These are the positions of the fields in a frame. The voice flag comes first, then the fields for the frequencies, and then
// the fields of each subframe.
const (
	wideFrameFields    = 8
	wideSubframeFields = 12

	fieldVoice     = 0
	fieldISF       = 1
	fieldWideLag   = 0
	fieldUnchanged = 1 // The pitch does not go through a filter.
	fieldGains     = 2
	fieldHighGain  = 3
	fieldHighBits  = 4
	fieldLowBits   = 8
)

var (
	wideFields = [...][]uint16{
		wideFields6k60[:], wideFields8k85[:], wideFields12k65[:], wideFields14k25[:], wideFields15k85[:],
		wideFields18k25[:], wideFields19k85[:], wideFields23k05[:], wideFields23k85[:],
	}

	widePitchFilter = celp.Interpolation{Table: pitchTable[:], Steps: 4, Taps: wideOrder}
	highPass31      = celp.SecondOrder{Zeros: [2]float32{-2, 1}, Poles: [2]float32{-1.978881836, 0.979125977}, Gain: 0.989501953}
	highPass400     = celp.SecondOrder{Zeros: [2]float32{-2, 1}, Poles: [2]float32{-1.787109375, 0.864257812}, Gain: 0.893554687}
)

// wide decodes a channel of AMR-WB.
type wide struct {
	noise
	random  int16 // The state of the noise generator.
	dither  int16 // The state of the generator for changes of the noise.
	changes bool  // The noise changes.
	quiet   int   // The number of frames without a voice.

	mode   int
	fields [wideFrameFields + 4*wideSubframeFields]uint16

	isf, lastISF spectrum
	residual     spectrum // The last difference from the predicted frequencies.
	isp          [4][wideOrder]float64
	lastISP      [wideOrder]float64
	lpc          [4]spectrum
	hasLast      bool // There is a frame before this one.

	lag, baseLag int
	excitation   [widePast + wideSubframe + 1]float32
	pitch, pulse [wideSubframe]float32 // The two parts of the excitation of this subframe.
	errors       [4]float32            // Refer to [celp.PredictGain].
	pitchGains   [6]float32            // The first one belongs to the present subframe.
	pulseGain    float32
	lastGain     float32 // The gain of the pulses in the last subframe.
	smoothedGain float32
	tilt         float32
	dispersion   dispersion

	synthesis [wideOrder + wideSubframe]float32
	low       [upsamplePast + wideSubframe]float32
	high      [highOrder + highSubframe]float32

	emphasis            float32
	passing31, passing4 [2]float32
	bandPast, lowPast   [firTaps]float32
	generator           lfg.Generator
}

// newWide makes the decoder for one channel.
func newWide() channel {
	c := &wide{random: noiseSeed, dither: noiseSeed, generator: lfg.New(1)}
	for i, v := range firstISF {
		c.lastISF[i] = float32(v) * isfUnit
	}
	c.errors = [4]float32{leastEnergy, leastEnergy, leastEnergy, leastEnergy}
	c.noise = makeNoise(3500./512, 3500/8/128., c.lastISF, c.lastISF)
	return c
}

// decode implements channel.
func (c *wide) decode(dst []float32, mode int, isGood bool, data []byte) error {
	c.mode = mode
	frame := goodSpeech
	switch {
	case mode == wideNoise && !isGood:
		frame = badNoise
	case mode == wideNoise && data[4]&0x10 != 0:
		frame = newNoise
		c.changes = data[4]&0x20 != 0
	case mode == wideNoise:
		frame = firstNoise
	case mode == wideLost:
		frame = lostSpeech
	case mode > wideNoise:
		frame = noData
	case !isGood:
		frame = badSpeech
	}
	if next := c.receive(frame, c.quiet >= hangover); next != speaking {
		c.makeNoise(dst, next, data)
		return nil
	}
	if frame != goodSpeech {
		clear(dst)
		return nil
	}
	unpack(c.fields[:], data, wideFields[mode])
	c.speak(dst)
	c.activity = speaking
	return nil
}

// speak makes the samples of a speech frame.
//
// Parameters:
//   - dst: the samples.
func (c *wide) speak(dst []float32) {
	c.readSpectrum()
	stability := c.stability()
	c.setPairs()
	if !c.hasLast {
		c.hasLast, c.lastISP = true, c.isp[3]
	}
	for i := range 3 {
		w := float64(isfWeights[i])
		for j, v := range c.isp[3] {
			c.isp[i][j] = float64((1-w)*c.lastISP[j]) + float64(w*v)
		}
	}
	for i := range c.lpc {
		celp.CoefficientsWide(c.lpc[i][:], c.isp[i][:])
	}

	energy := float32(0)
	hasVoice := c.fields[fieldVoice] != 0
	for i := range 4 {
		fields := c.fields[wideFrameFields+i*wideSubframeFields:][:wideSubframeFields]
		c.addPitch(int(fields[fieldWideLag]), i, fields[fieldUnchanged] != 0)
		c.setPulses(fields)
		c.sharpen()

		gains := &wideGains[fields[fieldGains]&127]
		if c.mode <= wide885 {
			gains = &wideGainsLow[fields[fieldGains]]
		}
		c.pitchGains[0] = float32(gains[0]) / (1 << 14)
		mean := celp.Dot(c.pulse[:], c.pulse[:]) / wideSubframe
		c.pulseGain = celp.PredictGain(float32(gains[1])/(1<<11), mean, &c.errors, wideEnergy, &wideEnergyWeights)
		voice := c.voice()
		c.tilt = float32(float64(float64(voice)*0.25) + 0.25)

		excitation := c.excitation[widePast:][:wideSubframe]
		celp.Mix(excitation, excitation, c.pulse[:], c.pitchGains[0], c.pulseGain)
		for j, v := range excitation {
			excitation[j] = float32(math.Trunc(float64(v)))
		}
		energy += celp.Dot(excitation, excitation)

		gain := c.smoothGain(voice, stability)
		var memory [wideSubframe]float32
		pulse := c.disperse(memory[:])
		emphasize(pulse, voice)
		c.finishSubframe(dst, i, gain, pulse, int(fields[fieldHighGain]), hasVoice, 1)
	}
	c.lastISP, c.lastISF = c.isp[3], c.isf

	isf := c.isf
	isf[wideOrder-1] *= 0.5
	c.remember(libm.Log232(max(energy, 1)/(4*wideSubframe)), isf[:])
	if c.quiet = min(c.quiet+1, manyFrames); hasVoice {
		c.quiet = 0
	}
}

// readSpectrum reads the immittance spectral frequencies of the last subframe.
func (c *wide) readSpectrum() {
	codes := c.fields[fieldISF:]
	isf := &c.isf
	set := func(at int, row []int16) {
		for i, v := range row {
			isf[at+i] = float32(v) * isfUnit
		}
	}
	add := func(at int, row []int16) {
		for i, v := range row {
			isf[at+i] += float32(float32(v) * isfUnit)
		}
	}
	set(0, isf1[codes[0]][:])
	set(9, isf2[codes[1]][:])
	if c.mode == wide660 {
		add(0, isfLow1[codes[2]][:])
		add(5, isfLow2[codes[3]][:])
		add(9, isfLow3[codes[4]][:])
	} else {
		add(0, isf21[codes[2]][:])
		add(3, isf22[codes[3]][:])
		add(6, isf23[codes[4]][:])
		add(9, isf24[codes[5]][:])
		add(12, isf25[codes[6]][:])
	}
	for i, v := range isf {
		sum := v + float32(float32(isfMean[i])*isfUnit)
		isf[i] = float32(float64(sum) + float64((1.0/3)*float64(c.residual[i])))
		c.residual[i] = v
	}
	celp.Separate(isf[:wideOrder-1], wideGap)
}

// setPairs calculates the immittance spectral pairs of the last subframe.
func (c *wide) setPairs() {
	c.isf[wideOrder-1] *= 2
	celp.Cosines(c.isp[3][:], c.isf[:])
}

// stability tells how small the changes of the frequencies are. The value for no change is 1.25.
func (c *wide) stability() float32 {
	sum := float32(0)
	for i := range wideOrder - 1 {
		d := c.isf[i] - c.lastISF[i]
		sum += float32(d * d)
	}
	return float32(max(0, 1.25-float64(float64(float64(sum)*0.8)*512)))
}

// addPitch calculates the part of the excitation that repeats.
//
// Parameters:
//   - code: the code of the pitch.
//   - subframe: the index of the subframe.
//   - isUnchanged: the pitch does not go through a filter.
func (c *wide) addPitch(code, subframe int, isUnchanged bool) {
	// The variable part is a number of quarters of a sample.
	var lag, part int
	isFull := subframe == 0 || subframe == 2 && c.mode != wide660
	switch {
	case !isFull && c.mode <= wide885:
		lag = (code + 1) >> 1
		lag, part = lag+c.baseLag, (code-2*lag)*2
	case !isFull:
		lag = (code + 1) >> 2
		lag, part = lag+c.baseLag, code-4*lag
	case c.mode <= wide885 && code < 116:
		lag = (code + 69) >> 1
		part = (code - 2*lag + 68) * 2
	case c.mode <= wide885:
		lag = code - 24
	case code < 376:
		lag = (code + 137) >> 2
		part = code - 4*lag + 136
	case code < 440:
		lag = (code + 257 - 376) >> 1
		part = (code - 2*lag + 256 - 376) * 2
	default:
		lag = code - 280
	}
	if isFull {
		c.baseLag = lag - 8
		if part < 0 {
			c.baseLag--
		}
		c.baseLag = min(max(c.baseLag, leastWideLag), mostWideLag-15)
	}
	c.lag = lag
	step := part
	if part > 0 {
		lag++
	} else {
		step += 4
	}
	widePitchFilter.Apply(c.excitation[:], widePast, widePast+1-lag, step, wideSubframe+1)
	excitation := c.excitation[widePast-1:]
	if isUnchanged {
		copy(c.pitch[:], excitation[1:])
		return
	}
	for i := range c.pitch {
		side := float64(0.18 * float64(excitation[i]))
		c.pitch[i] = float32(side + float64(0.64*float64(excitation[i+1])) + float64(0.18*float64(excitation[i+2])))
	}
	copy(excitation[1:], c.pitch[:])
}

// pulseReader reads the positions of the pulses in a track. The codes are from 3GPP TS 26.190, section 5.8.2.
type pulseReader struct {
	at    func(position int) int // This function returns the index of a sample for a position in the track.
	block []float32
}

// part returns some bits of a code.
//
// Parameters:
//   - code: the code.
//   - from: the first bit.
//   - bits: the number of bits.
func part(code, from, bits int) int { return code >> from & (1<<bits - 1) }

// read adds pulses to the block.
//
// Parameters:
//   - count: the number of pulses, from 1 to 6.
//   - code: the code.
//   - m: the number of bits of a position.
//   - start: the first position that the pulses can have.
func (r *pulseReader) read(count, code, m, start int) {
	half := 1 << (m - 1) // Half of the positions.
	switch count {
	case 1:
		r.add(start+part(code, 0, m), part(code, m, 1) != 0)
	case 2:
		isNegative := part(code, 2*m, 1) != 0
		first, second := part(code, m, m), part(code, 0, m)
		r.add(start+first, isNegative)
		r.add(start+second, isNegative != (first > second))
	case 3:
		r.read(2, part(code, 0, 2*m-1), m-1, start+part(code, 2*m-1, 1)*half)
		r.read(1, part(code, 2*m, m+1), m, start)
	case 4:
		switch part(code, 4*m-2, 2) { // The number of pulses in the first half.
		case 0: // All pulses are in one half.
			start += part(code, 4*m-3, 1) * half
			r.read(2, part(code, 0, 2*m-3), m-2, start+part(code, 2*m-3, 1)*half/2)
			r.read(2, part(code, 2*m-2, 2*m-1), m-1, start)
		case 1:
			r.read(1, part(code, 3*m-2, m), m-1, start)
			r.read(3, part(code, 0, 3*m-2), m-1, start+half)
		case 2:
			r.read(2, part(code, 2*m-1, 2*m-1), m-1, start)
			r.read(2, part(code, 0, 2*m-1), m-1, start+half)
		case 3:
			r.read(3, part(code, m, 3*m-2), m-1, start)
			r.read(1, part(code, 0, m), m-1, start+half)
		}
	case 5:
		r.read(3, part(code, 2*m+1, 3*m-2), m-1, start+part(code, 5*m-1, 1)*half)
		r.read(2, part(code, 0, 2*m+1), m, start)
	case 6:
		more := part(code, 6*m-5, 1) * half // The half that has more pulses.
		less := half - more
		switch part(code, 6*m-4, 2) {
		case 0:
			r.read(1, part(code, 0, m), m-1, start+more)
			r.read(5, part(code, m, 5*m-5), m-1, start+more)
		case 1:
			r.read(1, part(code, 0, m), m-1, start+less)
			r.read(5, part(code, m, 5*m-5), m-1, start+more)
		case 2:
			r.read(2, part(code, 0, 2*m-1), m-1, start+less)
			r.read(4, part(code, 2*m-1, 4*m-4), m-1, start+more)
		case 3:
			r.read(3, part(code, 3*m-2, 3*m-2), m-1, start)
			r.read(3, part(code, 0, 3*m-2), m-1, start+half)
		}
	}
}

// add adds a pulse.
//
// Parameters:
//   - position: the position in the track.
//   - isNegative: the sign of the pulse.
func (r *pulseReader) add(position int, isNegative bool) {
	if isNegative {
		r.block[r.at(position)]--
	} else {
		r.block[r.at(position)]++
	}
}

// setPulses reads the pulses of a subframe.
//
// Parameters:
//   - fields: the fields of the subframe.
func (c *wide) setPulses(fields []uint16) {
	clear(c.pulse[:])
	spacing, bits := 4, 4
	if c.mode == wide660 {
		spacing, bits = 2, 5
	}
	for track, count := range trackPulses[c.mode] {
		// The code has two parts. The number of bits in the low part depends on the number of pulses.
		code, shift := int(fields[fieldLowBits+track]), 0
		switch count {
		case 4:
			shift = 14
		case 5:
			shift = 10
		case 6:
			shift = 11
		}
		if shift > 0 {
			code += int(fields[fieldHighBits+track]) << shift
		}
		r := pulseReader{func(position int) int { return position*spacing + track }, c.pulse[:]}
		r.read(int(count), code, bits, 0)
	}
}

// sharpen changes the pulses to have more of the sound of the voice.
func (c *wide) sharpen() {
	last := float32(0)
	for i, v := range c.pulse {
		c.pulse[i] = v - float32(last*c.tilt)
		last = v
	}
	for i := c.lag; i < wideSubframe; i++ {
		c.pulse[i] = float32(float64(c.pulse[i]) + float64(float64(c.pulse[i-c.lag])*0.85))
	}
}

// voice returns 1 if the excitation is only the pitch, and -1 if it is only the pulses.
func (c *wide) voice() float32 {
	energy := func(block []float32, gain float32) float64 {
		return float64(float64(float64(celp.Dot(block, block))*float64(gain)) * float64(gain))
	}
	pitch, pulse := energy(c.pitch[:], c.pitchGains[0]), energy(c.pulse[:], c.pulseGain)
	return float32((pitch - pulse) / (pitch + pulse + 0.01))
}

// disperse gives the pulses a longer shape. It returns the block with the pulses.
//
// Parameters:
//   - memory: the space for the block.
func (c *wide) disperse(memory []float32) []float32 {
	if c.mode > wide885 {
		return c.pulse[:]
	}
	isOnset := float64(c.pulseGain) > 3*float64(c.lastGain)
	strength := c.dispersion.choose(c.pitchGains[0], c.pitchGains[:], isOnset)
	c.dispersion.last = strength
	if c.mode == wide885 {
		strength++
	}
	if strength >= noDispersion {
		return c.pulse[:]
	}
	shape := &strongShapeWide
	if strength == mediumDispersion {
		shape = &mediumShapeWide
	}
	clear(memory)
	for i, v := range c.pulse {
		if v != 0 {
			celp.AddTurned(memory, memory, shape[:], i, v)
		}
	}
	return memory
}

// smoothGain returns the gain of the pulses with smaller changes, if the sound is stable noise.
//
// Parameters:
//   - voice, stability: the results of the functions with these names.
func (c *wide) smoothGain(voice, stability float32) float32 {
	part := float32(float64(0.5*float64(1-voice)) * float64(stability))
	gain, limit := c.pulseGain, c.smoothedGain
	if gain < limit {
		limit = min(limit, gain+float32(gain*(6226./32768)))
	} else {
		limit = max(limit, float32(gain*(27536./32768)))
	}
	c.smoothedGain = limit
	return float32(part*limit) + float32((1-part)*gain)
}

// emphasize makes the high frequencies of the pulses louder.
//
// Parameters:
//   - pulse: the pulses.
//   - voice: the result of the function with this name.
func emphasize(pulse []float32, voice float32) {
	factor := float32(0.125 * float64(1+voice))
	last := pulse[0]
	pulse[0] -= float32(factor * pulse[1])
	for i := 1; i < len(pulse)-1; i++ {
		v := pulse[i]
		pulse[i] -= float32(factor * (last + pulse[i+1]))
		last = v
	}
	pulse[len(pulse)-1] -= float32(factor * last)
}

// finishSubframe makes the samples of a subframe from the excitation.
//
// Parameters:
//   - dst: the samples of the frame.
//   - subframe: the index of the subframe.
//   - gain: the gain of the pulses.
//   - pulse: the pulses.
//   - highCode: the code of the gain for the high band.
//   - hasVoice: the frame has a voice.
//   - volume: the volume of the high band.
func (c *wide) finishSubframe(
	dst []float32, subframe int, gain float32, pulse []float32, highCode int, hasVoice bool, volume float32,
) {
	var excitation [wideSubframe]float32
	pitchGain := c.pitchGains[0]
	celp.Mix(excitation[:], c.pitch[:], pulse, pitchGain, gain)
	if pitchGain > 0.5 && c.mode <= wide885 { // Make the pitch clearer.
		energy := celp.Dot(excitation[:], excitation[:])
		factor := float32(float64(0.25*float64(pitchGain)) * float64(pitchGain))
		celp.Mix(excitation[:], excitation[:], c.pitch[:], 1, factor)
		celp.SetEnergy(excitation[:], energy)
	}
	celp.Synthesize(c.synthesis[:], excitation[:], c.lpc[subframe][:])

	low := c.low[upsamplePast:]
	last := c.emphasis
	for i, v := range c.synthesis[wideOrder:] {
		last = v + float32(last*0.68)
		low[i] = last
	}
	c.emphasis = last
	highPass31.Apply(low, low, &c.passing31)
	dst = dst[subframe*highSubframe:][:highSubframe]
	c.upsample(dst)

	var high [highSubframe]float32
	highPass400.Apply(high[:wideSubframe], low, &c.passing4)
	c.addHighBand(dst, &high, subframe, celp.Dot(excitation[:], excitation[:]), c.highGain(high[:wideSubframe], highCode, hasVoice)*volume)

	copy(c.excitation[:widePast], c.excitation[wideSubframe:])
	copy(c.pitchGains[1:], c.pitchGains[:])
	c.lastGain = c.pulseGain
	copy(c.synthesis[:], c.synthesis[wideSubframe:])
	copy(c.low[:], c.low[wideSubframe:])
	copy(c.high[:], c.high[highSubframe:])
}

// upsample makes five samples from each four samples of the low band.
//
// Parameters:
//   - dst: the samples.
func (c *wide) upsample(dst []float32) {
	for i := range highSubframe / 5 {
		past := c.low[4*i+1:]
		dst[5*i] = past[upsampleDelay-1]
		for j := range upsampleTable {
			dst[5*i+1+j] = celp.Dot(upsampleTable[j][:], past[j:])
		}
	}
}

// highGain returns the gain of the high band.
//
// Parameters:
//   - low: the samples of the low band.
//   - code: the code of the gain.
//   - hasVoice: the frame has a voice.
func (c *wide) highGain(low []float32, code int, hasVoice bool) float32 {
	if c.mode == wide2385 {
		return float32(highGains[code]) / (1 << 14)
	}
	tilt := float32(0)
	if next := celp.Dot(low[:len(low)-1], low[1:]); next > 0 {
		tilt = next / celp.Dot(low, low)
	}
	factor := 1.25
	if hasVoice {
		factor = 1
	}
	return min(max(float32((1-float64(tilt))*factor), 0.1), 1)
}

// addHighBand makes noise for the frequencies from 6400 to 7000 Hz and adds it to the samples.
//
// Parameters:
//   - dst: the samples with the low band.
//   - memory: space for a subframe.
//   - subframe: the index of the subframe.
//   - energy: the energy of the low band.
//   - gain: the gain of the noise.
func (c *wide) addHighBand(dst []float32, memory *[highSubframe]float32, subframe int, energy, gain float32) {
	noise := memory[:]
	for i := range noise {
		noise[i] = float32(32768 - int(uint16(c.generator.Next())))
	}
	celp.SetEnergy(noise, float32(float32(energy*gain)*gain))

	var memoryLPC [highOrder]float32
	lpc, gamma := memoryLPC[:wideOrder], float32(0.6)
	if c.mode == wide660 {
		lpc, gamma = memoryLPC[:], 0.9
		c.extendSpectrum(&memoryLPC, subframe)
	} else {
		copy(lpc, c.lpc[subframe][:])
	}
	factor := gamma
	for i := range lpc {
		lpc[i] *= factor
		factor *= gamma
	}
	celp.Synthesize(c.high[highOrder-len(lpc):], noise, lpc)

	filter(noise, &highBandPass, &c.bandPast, c.high[highOrder:])
	if c.mode == wide2385 {
		filter(noise, &highLowPass, &c.lowPast, noise)
	}
	for i, v := range noise {
		dst[i] = float32((dst[i] + v) * (1. / 32768))
	}
}

// filter applies a filter to a block of the high band.
//
// Parameters:
//   - dst: the results.
//   - table: the filter.
//   - past: the last samples of the block before. The function replaces them.
//   - src: the samples. They can be the same memory as dst.
func filter(dst []float32, table *[firTaps + 1]float32, past *[firTaps]float32, src []float32) {
	var memory [firTaps + highSubframe]float32
	copy(memory[:], past[:])
	copy(memory[firTaps:], src)
	for i := range dst {
		dst[i] = celp.Dot(table[:], memory[i:])
	}
	copy(past[:], memory[highSubframe:])
}

// extendSpectrum calculates a filter for the high band from the frequencies of the low band.
//
// Parameters:
//   - lpc: the filter.
//   - subframe: the index of the subframe.
func (c *wide) extendSpectrum(lpc *[highOrder]float32, subframe int) {
	const last = highOrder - 1
	var isf [highOrder]float32
	weight := isfWeights[subframe]
	celp.Mix(isf[:wideOrder], c.lastISF[:], c.isf[:], weight, float32(1-float64(weight)))
	isf[last] = isf[wideOrder-1]

	var steps [wideOrder - 2]float32
	mean := float32(0)
	for i := range steps {
		steps[i] = isf[i+1] - isf[i]
		if i >= 2 {
			mean += float32(steps[i] * float32(1./(wideOrder-4)))
		}
	}
	// Find the distance at which the steps are the most similar.
	best, most := 0, float32(0)
	for lag := 2; lag < 5; lag++ {
		sum := float32(0)
		for i := 7; i < len(steps); i++ {
			v := float32((steps[i] - mean) * (steps[i-lag] - mean))
			sum += float32(v * v)
		}
		if lag == 2 || sum > most {
			best, most = lag-1, sum
		}
	}
	for i := wideOrder - 1; i < last; i++ {
		isf[i] = isf[i-1] + isf[i-1-best] - isf[i-2-best]
	}

	const base = wideOrder - 2
	target := min(float32(7965+float64(isf[2]-isf[3]-isf[4])/6), 7600)
	scale := float32(float64(0.5*float64(target-isf[base])) / float64(isf[last-1]-isf[base]))
	next := steps[:last-base-1]
	for i := range next {
		next[i] = float32(scale * (isf[base+1+i] - isf[base+i]))
	}
	for i := 1; i < len(next); i++ { // The filter must be stable.
		if next[i]+next[i-1] < 5 {
			if next[i] > next[i-1] {
				next[i-1] = 5 - next[i]
			} else {
				next[i] = 5 - next[i-1]
			}
		}
	}
	for i, v := range next {
		isf[base+1+i] = isf[base+i] + float32(v*isfUnit)
	}
	for i := range last {
		isf[i] = float32(float64(isf[i]) * 0.8)
	}
	isf[last] *= 2
	var isp [highOrder]float64
	celp.Cosines(isp[:], isf[:])
	celp.CoefficientsWide(lpc[:], isp[:])
}

// nextRandom returns the next number of a noise generator.
//
// Parameters:
//   - state: the state of the generator.
func nextRandom(state *int16) int {
	*state = int16(int(*state)*31821 + 13849)
	return int(*state)
}

// makeNoise makes the samples of a frame without speech.
//
// Parameters:
//   - dst: the samples.
//   - next: the activity of this frame.
//   - data: the bytes of a noise frame.
func (c *wide) makeNoise(dst []float32, next activity, data []byte) {
	if c.hasHangover && c.isNoiseFrame { // Use the last speech frames, which contain only the noise.
		energy, mean := c.average()
		c.energy, c.spectrum = max(energy+2, 0), mean
	}
	if c.isNoiseFrame {
		c.describe(func() { c.energy, c.spectrum = readNoise(data) })
	}
	energy, isf := c.interpolate(c.sinceUpdate)
	if c.changes {
		c.changeNoise(&energy, &isf)
	}
	c.isf = isf

	var excitation [4 * wideSubframe]float32
	for i := range excitation {
		excitation[i] = float32(nextRandom(&c.random) >> 4)
	}
	celp.SetEnergy(excitation[:], float32(float32(len(excitation))*libm.Exp232(energy-2)))
	c.finish(next)

	celp.Separate(c.isf[:wideOrder-1], wideGap)
	c.setPairs()
	celp.CoefficientsWide(c.lpc[0][:], c.isp[3][:])
	c.lpc[1], c.lpc[2], c.lpc[3] = c.lpc[0], c.lpc[0], c.lpc[0]
	for i := range 4 {
		c.pitchGains[0] = 0
		copy(c.pulse[:], excitation[i*wideSubframe:])
		const highVolume = 0.25
		c.finishSubframe(dst, i, 1, c.pulse[:], 0, c.quiet == 0, highVolume)
	}
	c.lastISP, c.lastISF = c.isp[3], c.isf

	clear(c.excitation[:])
	clear(c.residual[:])
	clear(c.pitchGains[:])
	c.hasLast, c.smoothedGain, c.dispersion, c.tilt, c.pulseGain, c.lastGain = false, 0, dispersion{}, 0, 0, 0
	c.activity = next
}

// readNoise reads the fields of a noise frame.
//
// Parameters:
//   - data: the bytes of the frame.
func readNoise(data []byte) (energy float32, isf spectrum) {
	r := bitio.NewReader(data)
	codes := [...]uint32{r.Bits(6), r.Bits(6), r.Bits(6), r.Bits(5), r.Bits(5)}
	at := 0
	for _, row := range [...][]int16{
		noiseISF1[codes[0]][:], noiseISF2[codes[1]][:], noiseISF3[codes[2]][:], noiseISF4[codes[3]][:], noiseISF5[codes[4]][:],
	} {
		for _, v := range row {
			isf[at] = float32(float32(v)*isfUnit) + float32(float32(noiseISFMean[at])*isfUnit)
			at++
		}
	}
	celp.Separate(isf[:wideOrder-1], wideGap)
	return float32(r.Bits(6)) * float32(1/2.625), isf
}

// changeNoise makes random changes to the properties of the noise.
//
// Parameters:
//   - energy: the logarithm of the energy.
//   - isf: the frequencies.
func (c *wide) changeNoise(energy *float32, isf *spectrum) {
	random := func() float32 {
		first := nextRandom(&c.dither) >> 1
		return float32(first+nextRandom(&c.dither)>>1) / 32768
	}
	// The macro for the limit in FFmpeg calculates its result two times, with different random numbers, if the first result is
	// above the limit.
	limited := func(least float64, next func() float64) float32 {
		if next() > least {
			return float32(next())
		}
		return float32(least)
	}
	factor := float32(256. / 32768)
	*energy = limited(0, func() float64 { return float64(*energy) + float64(float64(random())*(150./512)) })
	isf[0] = limited(wideGap, func() float64 { return float64(isf[0] + float32(random()*factor)) })
	for i := 1; i < wideOrder-1; i++ {
		factor += 2. / 32768
		v := isf[i] + float32(random()*factor)
		isf[i] = float32(max(float64(v), float64(isf[i-1])+448./32768))
	}
	isf[wideOrder-2] = min(isf[wideOrder-2], 0.5)
}
