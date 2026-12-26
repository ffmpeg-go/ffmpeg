// AMR narrowband decoder
// Copyright (c) 2006-2007 Robert Swain
// Copyright (c) 2009 Colin McQuillan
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

// Ported to Go from libavcodec/amrnbdec.c in FFmpeg 9.1.

package amr

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/celp"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// These are the modes of a frame. The names of the speech modes contain the bit rate.
const (
	narrow475 = iota
	narrow515
	narrow590
	narrow670
	narrow740
	narrow795
	narrow102
	narrow122
	narrowNoise
)

const (
	narrowOrder    = 10 // The number of filter coefficients.
	narrowSubframe = 40
	narrowFrame    = 4 * narrowSubframe
	narrowPast     = celp.MostLag + narrowOrder + 1

	narrowGap     = 50.0488 / 8000 // The smallest distance between two line spectral frequencies.
	lsfUnit       = 8000.0 / 32768 // The unit of the tables in Hz.
	leastEnergy   = -14            // In dB.
	mostSharpness = 0.79449462890625
	pairFactor    = 0.65 // The factor for the last difference from the mean, for 12.2 kbit/s.
	noisePulses   = 10
	narrowSeed    = 0x70816958
)

// These are the positions of the fields in a frame. There are 5 fields for the frequencies, and then the fields of each subframe.
const (
	narrowFrameFields    = 5
	narrowSubframeFields = 13

	fieldLag       = 0
	fieldPitchGain = 1
	fieldPulseGain = 2
	fieldPulses    = 3
)

var (
	narrowFields = [...][]uint16{
		narrowFields4k75[:], narrowFields5k15[:], narrowFields5k9[:], narrowFields6k7[:],
		narrowFields7k4[:], narrowFields7k95[:], narrowFields10k2[:], narrowFields12k2[:],
	}

	pitchFilter    = celp.Interpolation{Table: celp.Sinc60[:], Steps: 6, Taps: 10}
	narrowHighPass = celp.SecondOrder{
		Zeros: [2]float32{-2, 1}, Poles: [2]float32{-1.933105469, 0.935913085},
		Gain: float32(float64(float32(0.939819335)) * (2.0 / 32768)),
	}

	// These tables contain the powers of a number, for the filters that improve the sound.
	powers55 = [narrowOrder]float32{0.550000, 0.302500, 0.166375, 0.091506, 0.050328, 0.027681, 0.015224, 0.008373, 0.004605, 0.002533}
	powers70 = [narrowOrder]float32{0.700000, 0.490000, 0.343000, 0.240100, 0.168070, 0.117649, 0.082354, 0.057648, 0.040354, 0.028248}
	powers75 = [narrowOrder]float32{0.750000, 0.562500, 0.421875, 0.316406, 0.237305, 0.177979, 0.133484, 0.100113, 0.075085, 0.056314}

	// These tables contain the factors for the gains of lost frames. The index is the number of lost frames.
	pitchFade = [7]float32{32767. / 32768, 32112. / 32768, 32112. / 32768, 26214. / 32768, 9830. / 32768, 6553. / 32768, 6553. / 32768}
	pulseFade = [7]float32{
		32767. / 32768, 32112. / 32768, 32112. / 32768, 32112. / 32768, 32112. / 32768, 32112. / 32768, 22937. / 32768,
	}
)

type (
	narrowLSF = [narrowOrder]float32 // Line spectral frequencies or filter coefficients.
	narrowLSP = [narrowOrder]float64 // Line spectral pairs.
)

// gainHistory replaces the gains of lost frames.
type gainHistory struct {
	last     [5]float32
	previous float32 // The last gain.
	good     float32 // The last gain of a good frame.
}

// conceal returns the gain for a lost subframe.
//
// Parameters:
//   - fade: the factor for the gain.
func (g *gainHistory) conceal(fade float32) float32 {
	sorted := g.last
	for i := 1; i < len(sorted); i++ {
		for j := i; j > 0 && sorted[j-1] > sorted[j]; j-- {
			sorted[j-1], sorted[j] = sorted[j], sorted[j-1]
		}
	}
	return min(sorted[len(sorted)/2], g.previous) * fade
}

// add adds the gain of a subframe. It returns the gain, which is limited if the last frame was lost.
//
// Parameters:
//   - gain: the gain.
//   - isLost: the frame is lost.
//   - wasLost: the last frame was lost.
//   - most: the largest gain for the history.
func (g *gainHistory) add(gain float32, isLost, wasLost bool, most float32) float32 {
	if !isLost {
		if wasLost {
			gain = min(gain, g.good)
		}
		g.good = gain
	}
	g.previous = min(gain, most)
	copy(g.last[:], g.last[1:])
	g.last[len(g.last)-1] = g.previous
	return gain
}

// narrow decodes a channel of AMR-NB.
type narrow struct {
	noise
	random     uint32 // The state of the noise generator.
	level      float32
	change     float32 // The mean logarithm of the gain of the filter, which controls the changes of the noise.
	deviations [historySize]narrowLSF

	mode   int
	fields [narrowFrameFields + 4*narrowSubframeFields]uint16

	residual narrowLSFCodes // The last difference from the predicted frequencies.
	lsf      [4]narrowLSF
	meanLSF  narrowLSF
	lsp      [4]narrowLSP
	lastLSP  narrowLSP
	lpc      [4]narrowLSF

	lag          int
	excitation   [narrowPast + narrowSubframe]float32
	pitch, pulse [narrowSubframe]float32 // The two parts of the excitation of this subframe.
	pulses       celp.Pulses
	errors       [4]float32 // Refer to [celp.PredictGain].
	pitchGains   [5]float32 // The last one belongs to the present subframe.
	pulseGains   [5]float32
	sharpness    float32
	unstable     int // The number of subframes with a large change of the frequencies.
	stable       int // The number of subframes after a time with large changes.

	dispersion    dispersion
	lastPulseGain float32
	onset         int // The number of subframes that belong to the start of the voice.

	synthesis   [narrowOrder + narrowSubframe]float32
	formant     narrowLSF // The state of the filter that improves the sound.
	tilt        float32
	volume      float32
	highPassing [2]float32

	lost        int // The number of lost frames, up to 6.
	wasLost     bool
	lostRandom  uint32
	pitchLosses gainHistory
	pulseLosses gainHistory
}

// narrowLSFCodes contains frequencies with the unit lsfUnit.
type narrowLSFCodes = [narrowOrder]int16

// newNarrow makes the decoder for one channel.
func newNarrow() channel {
	c := &narrow{random: narrowSeed}
	var s, past spectrum
	for i := range narrowOrder {
		c.lastLSP[i] = float64(float32(int(firstPairs[i])*1000) / (1 << 15))
		c.lsf[3][i] = float32(firstMeanLSF[i]) / (1 << 15)
		s[i], past[i] = firstNoisePairs[i], float32(float64(float64(lsfMean[i])*(1.0/8000)))
	}
	c.meanLSF = c.lsf[3]
	c.errors = [4]float32{leastEnergy, leastEnergy, leastEnergy, leastEnergy}
	const energy = 3500. / 2048
	c.noise = makeNoise(energy, energy, s, past)
	c.activity = silent
	c.resetLosses()
	return c
}

// resetLosses resets the state for lost frames.
func (c *narrow) resetLosses() {
	const pitch, pulse = 1640. / 16384, 1
	c.lost, c.lostRandom = 0, noiseSeed
	c.pitchLosses = gainHistory{last: [5]float32{pitch, pitch, pitch, pitch, pitch}, good: 1}
	c.pulseLosses = gainHistory{last: [5]float32{pulse, pulse, pulse, pulse, pulse}, good: 1}
}

// decode implements channel.
func (c *narrow) decode(dst []float32, mode int, isGood bool, data []byte) error {
	var codes noiseCodes
	frame := goodSpeech
	switch {
	case mode > narrowNoise:
		frame = noData
	case mode == narrowNoise:
		codes = readNoiseCodes(data)
		c.mode = codes.mode
		switch {
		case !isGood:
			frame = badNoise
		case codes.hasValues:
			frame = newNoise
		default:
			frame = firstNoise
		}
	default:
		if c.mode = mode; !isGood {
			frame = badSpeech
		}
		unpack(c.fields[:], data, narrowFields[mode])
	}

	before := c.activity
	next := c.receive(frame, false)
	if next != speaking {
		c.makeNoise(dst, next, &codes)
		narrowHighPass.Apply(dst, dst, &c.highPassing)
		return nil
	}
	c.activity = speaking
	isLost := frame != goodSpeech
	switch {
	case before != speaking:
		c.lost, c.wasLost = 5, before == muted
	case isLost:
		c.lost = min(c.lost+1, 6)
	case c.lost == 6:
		c.lost = 5
	default:
		c.lost = 0
	}
	if frame == noData {
		c.makeFields()
	}
	return c.speak(dst, isLost)
}

// makeFields sets random fields for a lost frame.
func (c *narrow) makeFields() {
	c.lostRandom = (c.lostRandom*31821 + 13849) & 0xFFFF
	values := lostFields[c.lostRandom&0x7F:]
	for i, order := 0, narrowFields[c.mode]; order[0] != 0; i++ {
		c.fields[order[1]] = uint16(values[i]) & (1<<order[0] - 1)
		order = order[2+order[0]:]
	}
}

// speak makes the samples of a speech frame.
//
// Parameters:
//   - dst: the samples.
//   - isLost: the frame is lost.
func (c *narrow) speak(dst []float32, isLost bool) error {
	c.readSpectrum(isLost)
	for i := range c.lpc {
		celp.Coefficients(c.lpc[i][:], c.lsp[i][:])
	}
	energy := float32(0)
	c.pulses = celp.Pulses{}
	samples := c.synthesis[narrowOrder:]
	for i := range 4 {
		fields := c.fields[narrowFrameFields+i*narrowSubframeFields:][:narrowSubframeFields]
		c.addPitch(int(fields[fieldLag]), i, isLost)
		c.setPulses(fields[fieldPulses:], i)
		c.setGains(fields, i, isLost)
		if c.lag == 0 {
			return audiodec.ErrPacket
		}
		c.pulses.Add(c.pulse[:], 1)
		gain := &c.pulseGains[4]
		if isLost {
			*gain = c.pulseLosses.conceal(pulseFade[c.lost])
			c.skipPrediction()
		} else {
			mean := celp.Dot(c.pulse[:], c.pulse[:]) / narrowSubframe
			*gain = celp.PredictGain(*gain, mean, &c.errors, narrowMeanEnergy[c.mode], &narrowEnergyWeights)
		}
		*gain = c.pulseLosses.add(*gain, isLost, c.wasLost, math.MaxFloat32)

		excitation := c.excitation[narrowPast:]
		for j := range excitation {
			excitation[j] *= c.pitchGains[4]
		}
		c.pulses.Add(excitation, *gain)
		for j, v := range excitation { // Without this step, there is noise in silence.
			excitation[j] = float32(math.Trunc(float64(v)))
		}

		smooth := c.smoothGain(&c.lsf[i])
		var memory [narrowSubframe]float32
		pulse := c.disperse(memory[:], smooth)
		if !c.synthesize(&c.lpc[i], smooth, pulse, false) {
			c.synthesize(&c.lpc[i], smooth, pulse, true)
		}
		for _, v := range samples {
			energy += float32(v * v)
		}
		c.improve(dst[i*narrowSubframe:][:narrowSubframe], &c.lpc[i])

		c.pulses.Clear(c.pulse[:])
		c.lastLSP = c.lsp[3]
		copy(c.excitation[:], c.excitation[narrowSubframe:])
		copy(c.pitchGains[:], c.pitchGains[1:])
		copy(c.pulseGains[:], c.pulseGains[1:])
		copy(c.synthesis[:], c.synthesis[narrowSubframe:])
	}
	narrowHighPass.Apply(dst, dst, &c.highPassing)
	c.wasLost = isLost
	c.remember(float32(0.5*libm.Log232(max(energy, 1)/narrowFrame)), c.lsf[3][:])
	c.updateMean(&c.lsf[3])
	return nil
}

// updateMean adds a frame to the mean frequencies.
//
// Parameters:
//   - lsf: the frequencies.
func (c *narrow) updateMean(lsf *narrowLSF) { celp.Mix(c.meanLSF[:], c.meanLSF[:], lsf[:], 0.84, 0.16) }

// readSpectrum calculates the line spectral pairs of all subframes.
//
// Parameters:
//   - isLost: the frame is lost.
func (c *narrow) readSpectrum(isLost bool) {
	isPair := c.mode == narrow122 // This mode has the frequencies for two subframes.
	switch {
	case isLost && isPair:
		c.concealSpectrum(&lsfMean122, nil, 31128./32768, 1639./32768)
		c.lsp[1] = c.lsp[3]
	case isLost:
		c.concealSpectrum(&lsfMean, &lsfPrediction, 29491./32768, 3277./32768)
	case isPair:
		codes := c.fields[:]
		sign := int16(1)
		if codes[2]&1 != 0 {
			sign = -1
		}
		rows := [...]*[4]int16{
			&lsfPair1[codes[0]], &lsfPair2[codes[1]], &lsfPair3[codes[2]>>1], &lsfPair4[codes[3]], &lsfPair5[codes[4]],
		}
		var mean narrowLSF
		for i, v := range c.residual {
			mean[i] = float32(float64(float64(v)*lsfUnit*pairFactor) + float64(lsfMean122[i]))
		}
		for half := range 2 {
			var lsf narrowLSF
			for i := range lsf {
				v := rows[i/2][2*half+i&1]
				if i/2 == 2 {
					v *= sign
				}
				c.residual[i] = v
				lsf[i] = float32(float64(float64(v)*(lsfUnit/8000)) + float64(float64(mean[i])*(1.0/8000)))
			}
			c.setSpectrum(&lsf, 2*half+1)
		}
	default:
		codes := c.fields[:]
		first, second, third := &lsf1[codes[0]&0xFF], &lsf2[codes[1]], &lsf3[codes[2]]
		if c.mode == narrow795 {
			first = &lsf1Mode795[codes[0]]
		} else if c.mode <= narrow515 {
			second, third = &lsf2[codes[1]<<1], &lsf3Low[codes[2]]
		}
		var residual narrowLSFCodes
		copy(residual[:], first[:])
		copy(residual[3:], second[:])
		copy(residual[6:], third[:])
		var lsf narrowLSF
		for i, v := range residual {
			sum := float32(v) + float32(float32(c.residual[i])*lsfPrediction[i])
			lsf[i] = float32(float64(float64(sum)*(lsfUnit/8000)) + float64(float64(lsfMean[i])*(1.0/8000)))
		}
		c.residual = residual
		c.setSpectrum(&lsf, 3)
	}

	if isPair {
		for i := range narrowOrder {
			c.lsp[0][i] = float64(0.5*c.lastLSP[i]) + float64(0.5*c.lsp[1][i])
			c.lsp[2][i] = float64(0.5*c.lsp[1][i]) + float64(0.5*c.lsp[3][i])
		}
		return
	}
	for j, last := range c.lastLSP {
		step := float64((c.lsp[3][j] - last) * 0.25)
		for i := range 3 {
			c.lsp[i][j] = last + float64(step*float64(i+1))
		}
	}
}

// concealSpectrum moves the last frequencies to their mean.
//
// Parameters:
//   - mean: the mean frequencies.
//   - prediction: the factors for the last difference. If it is nil, all are pairFactor.
//   - old, target: the weights of the last frequencies and of the mean.
func (c *narrow) concealSpectrum(mean, prediction *narrowLSF, old, target float32) {
	var lsf narrowLSF
	for i, m := range mean {
		lsf[i] = float32((float32(float32(old*c.lsf[3][i])*8000) + float32(target*m)) * float32(1.0/8000))
		last := float64(pairFactor * float64(c.residual[i]))
		if prediction != nil {
			last = float64(float32(prediction[i] * float32(c.residual[i])))
		}
		residual := (float64(float32(lsf[i]*8000)) - (float64(m) + float64(last*lsfUnit))) / lsfUnit
		c.residual[i] = int16(min(max(math.RoundToEven(float64(float32(residual))), math.MinInt16), math.MaxInt16))
	}
	c.setSpectrum(&lsf, 3)
}

// setSpectrum sets the line spectral pairs of a subframe.
//
// Parameters:
//   - lsf: the frequencies.
//   - subframe: the index of the subframe. For the last one, the function also sets the frequencies of all subframes.
func (c *narrow) setSpectrum(lsf *narrowLSF, subframe int) {
	celp.Separate(lsf[:], narrowGap)
	if subframe == 3 {
		for i := range c.lsf {
			celp.Mix(c.lsf[i][:], c.lsf[3][:], lsf[:], 0.25*float32(3-i), 0.25*float32(i+1))
		}
	}
	celp.Cosines(c.lsp[subframe][:], lsf[:])
}

// addPitch calculates the part of the excitation that repeats.
//
// Parameters:
//   - code: the code of the pitch.
//   - subframe: the index of the subframe.
//   - isLost: the frame is lost.
func (c *narrow) addPitch(code, subframe int, isLost bool) {
	lag, part := c.lag, 0
	isFull := subframe == 0 || subframe == 2
	switch {
	case isLost:
		if c.mode != narrow122 {
			lag = min(lag+1, celp.MostLag)
		}
	case c.mode == narrow122 && isFull && code < 463:
		lag = (code + 107) * 10923 >> 16 // This divides by 6.
		part = code - 6*lag + 105
	case c.mode == narrow122 && isFull:
		lag = code - 368
	case c.mode == narrow122:
		const least = 18
		step := (code+5)*10923>>16 - 1
		lag, part = step+min(max(lag-5, least), celp.MostLag-9), code-6*step-3
	default:
		bits := 6
		if c.mode <= narrow670 {
			bits = 4
		} else if c.mode == narrow795 {
			bits = 5
		}
		lag, part = celp.Lag(code, lag, subframe == 0 || subframe == 2 && c.mode > narrow515, bits)
		part *= 2
	}
	c.lag = lag
	step := part
	if part > 0 {
		lag++
	} else {
		step += 6
	}
	pitchFilter.Apply(c.excitation[:], narrowPast, narrowPast+1-lag, step, narrowSubframe)
	copy(c.pitch[:], c.excitation[narrowPast:])
}

// setPulses reads the positions and the signs of the pulses.
//
// Parameters:
//   - codes: the codes of the pulses.
//   - subframe: the index of the subframe.
func (c *narrow) setPulses(codes []uint16, subframe int) {
	p := &c.pulses
	switch c.mode {
	case narrow122:
		p.SetPairs(codes, grayPositions[:], 5, 3)
		return
	case narrow102:
		c.setEightPulses(codes)
		return
	}
	code := int(codes[0])
	x := &p.Positions
	position := func(shift int) int { return code >> shift & 7 }
	switch {
	case c.mode <= narrow515:
		start := code>>3&8 + 2*subframe
		x[0] = position(0)*5 + int(trackStarts[start])
		x[1] = position(3)*5 + int(trackStarts[start+1])
		p.Count = 2
	case c.mode == narrow590:
		x[0] = position(1)*5 + code&1*2 + 1
		start := code >> 4 & 3
		x[1] = position(6)*5 + start + start/3
		p.Count = 2
		if x[0] == x[1] {
			p.Count = 1
		}
	case c.mode == narrow670:
		x[0] = position(0) * 5
		x[1] = position(4)*5 + code>>2&2 + 1
		x[2] = position(8)*5 + code>>6&2 + 2
		p.Count = 3
	default:
		x[0] = int(grayPositions[position(0)])
		x[1] = int(grayPositions[position(3)]) + 1
		x[2] = int(grayPositions[position(6)]) + 2
		x[3] = int(grayPositions[position(10)]) + code>>9&1 + 3
		p.Count = 4
	}
	for i := range p.Count {
		p.Signs[i] = float32(int(codes[1])>>i&1)*2 - 1
	}
}

// setEightPulses reads the pulses for 10.2 kbit/s. Some codes contain the positions of two or three pulses. The lowest bit of
// each position is separate, and the rest is a number with the base 5.
//
// Parameters:
//   - codes: the signs of the first four pulses, and then the positions.
func (c *narrow) setEightPulses(codes []uint16) {
	var x [8]int
	three := func(code uint16, i, j, k int) {
		digits, bits := baseFive[code>>3], int(code)
		x[i] = int(digits[2])*2 + bits&1
		x[j] = int(digits[1])*2 + bits>>1&1
		x[k] = int(digits[0])*2 + bits>>2&1
	}
	three(codes[4], 0, 4, 1)
	three(codes[5], 2, 6, 5)
	code := int(codes[6])
	digits := (code>>2*25 + 12) >> 5
	low, high := digits%5, digits/5
	if high&1 != 0 {
		low = 4 - low
	}
	x[3], x[7] = low*2+code&1, high*2+code>>1&1
	c.pulses.Count = len(x)
	for i := range 4 {
		sign := float32(1)
		if codes[i] != 0 {
			sign = -1
		}
		c.pulses.SetPair(i, x[i]*4+i, x[i+4]*4+i, sign)
	}
}

// setGains reads the gain of the pitch, and the factor for the gain of the pulses. It then sets the repetition of the pulses.
//
// Parameters:
//   - fields: the fields of the subframe.
//   - subframe: the index of the subframe.
//   - isLost: the frame is lost.
func (c *narrow) setGains(fields []uint16, subframe int, isLost bool) {
	pitch, pulse := &c.pitchGains[4], &c.pulseGains[4]
	code := int(fields[fieldPitchGain])
	switch {
	case isLost:
		*pitch = c.pitchLosses.conceal(pitchFade[c.lost])
	case c.mode == narrow122 || c.mode == narrow795:
		*pitch, *pulse = float32(pitchGains[code])/16384, float32(pulseGains[fields[fieldPulseGain]])/2048
	default:
		var gains [2]uint16
		if c.mode >= narrow670 {
			gains = gainsHigh[code]
		} else if c.mode >= narrow515 {
			gains = gainsLow[code]
		} else { // Two subframes have one code.
			first := narrowFrameFields + subframe&2*narrowSubframeFields
			gains = gainsLowest[int(c.fields[first+fieldPitchGain])*2+subframe&1]
		}
		*pitch, *pulse = float32(gains[0])/16384, float32(gains[1])/4096
	}
	*pitch = c.pitchLosses.add(*pitch, isLost, c.wasLost, 1)

	if c.mode == narrow122 {
		c.sharpness = min(*pitch, 1)
	}
	c.pulses.Lag, c.pulses.Factor = c.lag, c.sharpness
	if c.mode != narrow475 || subframe&1 != 0 {
		c.sharpness = min(max(*pitch, 0), mostSharpness)
	}
}

// skipPrediction adds the mean error to the errors of the prediction, for a lost frame.
func (c *narrow) skipPrediction() {
	sum := float32(0)
	for _, v := range c.errors {
		sum += v
	}
	copy(c.errors[:], c.errors[1:])
	c.errors[3] = max(float32(sum*0.25), leastEnergy)
}

// smoothGain returns the gain of the pulses with smaller changes, if the frequencies do not change.
//
// Parameters:
//   - lsf: the frequencies of the subframe.
func (c *narrow) smoothGain(lsf *narrowLSF) float32 {
	change := float32(0)
	for i, mean := range c.meanLSF {
		change = float32(float64(change) + math.Abs(float64(mean-lsf[i]))/float64(mean))
	}
	if c.unstable++; float64(change) <= 0.65 {
		c.unstable = 0
	}
	if c.unstable > 10 {
		c.stable = 0
		c.unstable--
	}
	gains := &c.pulseGains
	if c.stable < 40 {
		c.stable++
	} else if c.mode < narrow740 || c.mode == narrow102 {
		part := min(max(float32(float64(4*float64(change))-1.6), 0), 1)
		mean := float32(float64(gains[0]+gains[1]+gains[2]+gains[3]+gains[4]) * 0.2)
		return float32(float64(float32(part*gains[4])) + float64((1-float64(part))*float64(mean)))
	}
	return gains[4]
}

// disperse gives the pulses a longer shape. It returns the block with the pulses.
//
// Parameters:
//   - memory: the space for the block.
//   - gain: the gain of the pulses.
func (c *narrow) disperse(memory []float32, gain float32) []float32 {
	if gain > 2*c.lastPulseGain {
		c.onset = 2
	} else if c.onset > 0 {
		c.onset--
	}
	strength := noDispersion
	if gain >= 5 {
		strength = c.dispersion.choose(c.pitchGains[4], c.pitchGains[:], c.onset > 0)
	}
	c.dispersion.last, c.lastPulseGain = strength, gain
	if strength == noDispersion || c.mode == narrow740 || c.mode >= narrow102 {
		return c.pulse[:]
	}
	shape := &mediumShape
	if strength == strongDispersion {
		if shape = &strongShape; c.mode == narrow795 {
			shape = &strongShape795
		}
	}
	c.pulses.Disperse(memory, shape[:])
	return memory
}

// synthesize changes the excitation to sound. It returns false if a sample is too large.
//
// Parameters:
//   - lpc: the filter.
//   - gain: the gain of the pulses.
//   - pulse: the pulses.
//   - isLimited: a sample was too large. The function makes the pitch smaller.
func (c *narrow) synthesize(lpc *narrowLSF, gain float32, pulse []float32, isLimited bool) bool {
	if isLimited {
		for i := range c.pitch {
			c.pitch[i] *= 0.25
		}
	}
	var excitation [narrowSubframe]float32
	pitchGain := c.pitchGains[4]
	celp.Mix(excitation[:], c.pitch[:], pulse, pitchGain, gain)
	if pitchGain > 0.5 && !isLimited { // Make the pitch clearer.
		energy := celp.Dot(excitation[:], excitation[:])
		factor := float64(0.5 * min(float64(pitchGain), mostSharpness))
		if c.mode == narrow122 {
			factor = float64(0.25 * min(float64(pitchGain), 1))
		}
		celp.Mix(excitation[:], excitation[:], c.pitch[:], 1, float32(float64(pitchGain)*factor))
		celp.SetEnergy(excitation[:], energy)
	}
	celp.Synthesize(c.synthesis[:], excitation[:], lpc[:])
	for _, v := range c.synthesis[narrowOrder:] {
		if v > 32768 || v < -32768 {
			return false
		}
	}
	return true
}

// improve applies the last filters to a subframe. They make the noise between the strong frequencies less loud.
//
// Parameters:
//   - dst: the samples.
//   - lpc: the filter of the subframe.
func (c *narrow) improve(dst []float32, lpc *narrowLSF) {
	samples := c.synthesis[narrowOrder:]
	energy := celp.Dot(samples, samples)
	zeros, poles := &powers55, &powers70
	if c.mode == narrow122 || c.mode == narrow102 {
		zeros, poles = &powers70, &powers75
	}
	var zero, pole narrowLSF
	for i, v := range lpc {
		zero[i], pole[i] = v*zeros[i], v*poles[i]
	}
	var memory [narrowOrder + narrowSubframe]float32
	copy(memory[:], c.formant[:])
	celp.Synthesize(memory[:], samples, pole[:])
	copy(c.formant[:], memory[narrowSubframe:])
	celp.Whiten(dst, memory[:], zero[:])
	celp.CompensateTilt(dst, tiltOf(&zero, &pole), &c.tilt)
	celp.FollowEnergy(dst, energy, 0.9, &c.volume)
}

// tiltOf returns the tilt of a filter.
//
// Parameters:
//   - zero, pole: the coefficients.
func tiltOf(zero, pole *narrowLSF) float32 {
	const size = 22
	var memory [narrowOrder + size]float32
	impulse := memory[narrowOrder:]
	impulse[0] = 1
	copy(impulse[1:], zero[:])
	celp.Synthesize(memory[:], impulse, pole[:])
	next := celp.Dot(impulse[:size-1], impulse[1:])
	if !(next >= 0) {
		return 0
	}
	return float32(float64(next/celp.Dot(impulse, impulse)) * 0.8)
}

// noiseCodes contains the fields of a noise frame.
type noiseCodes struct {
	lsf       [4]int
	energy    int
	hasValues bool
	mode      int // The mode of the speech before the noise.
}

// readNoiseCodes reads a noise frame.
//
// Parameters:
//   - data: the bytes of the frame.
func readNoiseCodes(data []byte) (c noiseCodes) {
	r := bitio.NewReader(data)
	for i, bits := range [...]int{3, 8, 9, 9} {
		c.lsf[i] = int(r.Bits(bits))
	}
	c.energy = int(r.Bits(6))
	c.hasValues = r.Bits(1) != 0
	mode := int(r.Bits(3))
	c.mode = mode>>2&1 | mode&2 | mode&1<<2
	return c
}

// frequencies returns the line spectral frequencies of a noise frame.
func (c *noiseCodes) frequencies() (lsf narrowLSF) {
	for i := range lsf {
		var v int16
		switch {
		case i < 3:
			v = lsf1[c.lsf[1]][i]
		case i < 6:
			v = lsf2[c.lsf[2]][i-3]
		default:
			v = lsf3[c.lsf[3]][i-6]
		}
		sum := float32(int(v)+int(noiseLSF[c.lsf[0]][i])) / (1 << 15)
		lsf[i] = float32(float64(sum) + float64(float64(lsfMean[i])*(1.0/8000)))
	}
	celp.Separate(lsf[:], narrowGap)
	return lsf
}

// bits returns random bits.
//
// Parameters:
//   - n: the number of bits.
func (c *narrow) bits(n int) (v int) {
	for range n {
		next := (c.random ^ c.random>>28) & 1
		v = v<<1 | int(c.random&1)
		c.random = c.random>>1 | next<<30
	}
	return v
}

// makeNoise makes the samples of a frame without speech.
//
// Parameters:
//   - dst: the samples.
//   - next: the activity of this frame.
//   - codes: the fields of a noise frame.
func (c *narrow) makeNoise(dst []float32, next activity, codes *noiseCodes) {
	toPairs := func(lsf *narrowLSF) (lsp narrowLSP) {
		celp.Separate(lsf[:], narrowGap)
		celp.Cosines(lsp[:], lsf[:])
		return lsp
	}
	setPairs := func(lsp narrowLSP) {
		for i, v := range lsp {
			c.spectrum[i] = float32(v)
		}
	}
	if c.hasHangover && c.isNoiseFrame { // Use the last speech frames, which contain only the noise.
		energy, mean := c.average()
		c.level = noiseLevels[codes.mode]
		c.energy = energy - c.level
		c.setDeviations()
		setPairs(toPairs((*narrowLSF)(mean[:])))
	}
	if c.isNoiseFrame {
		c.describe(func() {
			lsf := codes.frequencies()
			setPairs(toPairs(&lsf))
			c.energy = -16
			if codes.energy != 0 {
				c.energy = float32(float32(codes.energy)/4) - 2.5
			}
		})
		first := max(min(c.energy-9000./1024, 0), leastEnergy)
		c.errors = [4]float32{first, first, first, first}
	}
	c.level = float32(0.9*c.level) + float32(0.1*noiseLevels[c.mode])

	energy, s := c.interpolate(1 + c.sinceUpdate)
	change := min(max(1-float32((c.change-0.6)*0.3), 0), 1)
	deviation := &c.deviations[c.bits(3)]
	var lsf, changed narrowLSF
	for i := range lsf {
		cosine := min(max(s[i], -1), 1)
		lsf[i] = float32(float64(libm.Acos32(cosine)) / (2 * math.Pi))
		changed[i] = lsf[i] + float32(change*deviation[i])
	}
	lsp, changedLSP := toPairs(&lsf), toPairs(&changed)
	c.lsf[3], c.lastLSP = lsf, lsp // The next speech frame starts from here.
	c.updateMean(&lsf)

	var lpc, changedLPC narrowLSF
	celp.Coefficients(lpc[:], lsp[:])
	celp.Coefficients(changedLPC[:], changedLSP[:])
	gain := filterGain(lpc)
	c.change = float32(0.9*c.change) + float32(0.1*gain)
	c.resetSpeech(next)
	volume := float32(libm.Exp232(energy+4-gain+c.level) * 0.125)
	for i := range 4 {
		var excitation [narrowSubframe]float32
		for j := range noisePulses {
			at := c.bits(2)*noisePulses + j
			excitation[at] = float32(float32(2*c.bits(1)-1) * volume)
		}
		celp.Synthesize(c.synthesis[:], excitation[:], changedLPC[:])
		c.improve(dst[i*narrowSubframe:][:narrowSubframe], &lpc)
		copy(c.synthesis[:], c.synthesis[narrowSubframe:])
	}

	if next == muted {
		c.lastSpectrum = c.spectrum
	}
	c.finish(next)
	c.activity = next
}

// resetSpeech resets most of the state for speech.
//
// Parameters:
//   - next: the activity of this frame.
func (c *narrow) resetSpeech(next activity) {
	clear(c.excitation[:])
	clear(c.residual[:])
	clear(c.pitchGains[:])
	clear(c.pulseGains[:])
	c.sharpness, c.lag = 0, 40
	c.resetLosses()
	c.wasLost = next == muted
	c.unstable, c.stable = 10, 0
	c.dispersion, c.onset, c.lastPulseGain = dispersion{}, 0, 0
}

// setDeviations calculates the changes of the frequencies in the last speech frames. The noise gets the same changes.
func (c *narrow) setDeviations() {
	const soft, hard = 655. / 32768, 1310. / 32768
	for j := range narrowOrder {
		mean := float32(0)
		for i := range historySize {
			mean += c.spectra[i][j]
		}
		mean = float32(mean / historySize)
		for i := range historySize {
			v := float32((c.spectra[i][j] - mean) * deviationScale[j])
			size := max(v, -v)
			if size > soft {
				size = soft + float32((size-soft)*0.25)
			}
			if size = min(size, hard); v < 0 {
				size = -size
			}
			c.deviations[i][j] = size
		}
	}
}

// filterGain returns the logarithm of the gain of a filter.
//
// Parameters:
//   - lpc: the filter.
func filterGain(lpc narrowLSF) float32 {
	var reflections, next narrowLSF
	for m := narrowOrder - 1; m >= 0; m-- {
		k := lpc[m]
		reflections[m] = k
		for i := range m {
			next[i] = (lpc[i] - float32(k*lpc[m-1-i])) / (1 - float32(k*k))
		}
		copy(lpc[:m], next[:m])
	}
	energy := float32(1)
	for _, k := range reflections {
		energy *= 1 - float32(k*k)
	}
	return float32(-0.5 * libm.Log232(max(energy, 1e-6)))
}
