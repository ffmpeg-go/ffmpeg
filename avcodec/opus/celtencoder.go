// Opus encoder
// Copyright (c) 2017 Rostislav Pehlivanov <atomnuker@gmail.com>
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

// Ported to Go from libavcodec/opus/enc.c and libavcodec/opus/enc_psy.c in FFmpeg 9.1.

package opus

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// newEncoderTransform makes a forward transform.
//
// Parameters:
//   - size: the logarithm of the number of short blocks in the frame.
func newEncoderTransform(size int) (*tx.Transform[float32], error) {
	return tx.New[float32](tx.MDCT, shortBlock<<size, false, float64(int(68)<<(analysisSize-size)), 0)
}

// celtEncoder encodes CELT frames. It embeds the functions that it has in common with the decoder.
type celtEncoder struct {
	celtFrame
	writer      rangeEncoder
	trial       rangeEncoder              // It measures the bits, but nobody uses its output.
	transforms  [2]*tx.Transform[float32] // For short blocks and for the full frame.
	emphasis    [2]float32
	lastEnergy  [2][maxBands]float32 // The energies that the decoder has after the last frame.
	errors      [2][maxBands]float32 // The errors of the energies in the stream.
	block       [2 * maxCeltFrame]float32
	trialBands  [2][maxBandSize]float32
	trialOutput [2][maxBandSize]float32
}

const maxBandSize = 22 << analysisSize // The number of samples in the largest band.

// newCeltEncoder makes an encoder.
//
// Parameters:
//   - channels: the number of channels.
//   - size: the logarithm of the number of short blocks in a frame.
//   - keepPhase: do not use the flag that the channels have opposite signs.
func newCeltEncoder(channels, size int, keepPhase bool) (*celtEncoder, error) {
	e := &celtEncoder{celtFrame: celtFrame{isEncoder: true, channels: channels, size: size, keepPhase: keepPhase, endBand: maxBands,
		search: new(pulseSearch)}}
	for i, size := range [2]int{0, size} {
		var err error
		if e.transforms[i], err = newEncoderTransform(size); err != nil {
			return nil, err
		}
	}
	return e, nil
}

// encodeSilence encodes a silent frame. It contains only one flag. The decoder then sets the energies to the lowest value.
func (e *celtEncoder) encodeSilence() {
	e.writer.reset()
	e.writer.flag(true, 15)
	for c := range e.lastEnergy {
		for i := range e.lastEnergy[c] {
			e.lastEnergy[c][i] = silentEnergy
		}
	}
	e.emphasis = [2]float32{}
}

// encode encodes a frame into the field writer.
//
// Parameters:
//   - last, next: the last frame and the present one.
//   - a: the analyzer. Its first step is for the frame.
func (e *celtEncoder) encode(last, next inputFrame, a *analyzer) {
	e.isTransient, e.blocks = a.hasChange(), 1
	if e.isTransient {
		e.blocks = 1 << e.size
	}
	e.trim, e.skipFloor, e.intensityBand, e.isDual, e.spread = 5, maxBands, maxBands, false, spreadNormal
	e.resolution = [maxBands]int{}

	e.transform(last, next)
	e.findEnergies()
	e.setWeights(a)
	e.findStereo(a.lambda)
	table := e.findResolutions(&a.steps[0])

	w := &e.writer
	w.reset()
	e.coder = w
	w.flag(false, 15) // The frame is not silent.
	if w.tell()+16 <= e.bits {
		w.flag(false, 1) // FFmpeg never uses the filter for the pitch.
	}
	if e.size > 0 && w.tell()+3 <= e.bits {
		w.flag(e.isTransient, 3)
	}
	e.writeCoarseEnergy()
	e.writeResolutions(table)
	e.allocate()
	e.writeFineEnergy()
	e.codeBands()
	if e.collapseBits > 0 {
		w.raw(1, 1) // The decoder fills short blocks without pulses.
	}
	e.writeFinalEnergy()
	for c := range e.channels {
		for i, v := range e.channelData[c].energy {
			e.lastEnergy[c][i] = v + e.errors[c][i]
		}
	}
}

// transform calculates the spectrum. Before that, it makes the high frequencies louder.
//
// Parameters:
//   - last, next: the last frame and the present one.
func (e *celtEncoder) transform(last, next inputFrame) {
	size := shortBlock << e.size
	for c := range e.channels {
		// The block has zeros at the start and at the end, and the windows are between them.
		clear(e.block[:])
		start := (size - shortBlock) / 2
		if e.isTransient {
			start = 0
		}
		x := e.block[start:][:size+shortBlock]
		copy(x, last[c][size-shortBlock:])
		copy(x[shortBlock:], next[c])
		state := e.emphasis[c]
		for i, v := range x {
			if i == size {
				e.emphasis[c] = state // The next frame filters the last samples again.
			}
			x[i] = v - state
			state = float32(v * deemphasis)
		}

		spectrum := e.channelData[c].spectrum[:]
		if e.isTransient {
			var short [2 * shortBlock]float32
			for i := range e.blocks {
				audiodsp.Window.Best(short[:], x[i*shortBlock:][:shortBlock], x[(i+1)*shortBlock:][:shortBlock], celtWindow[:])
				e.transforms[0].Real(spectrum[i:], short[:], e.blocks)
			}
			continue
		}
		for i, w := range celtWindow {
			x[i] *= w
			x[len(x)-1-i] *= w
		}
		e.transforms[1].Real(spectrum, e.block[:2*size], 1)
	}
}

// findEnergies calculates the energy of each band, and normalizes the spectra.
func (e *celtEncoder) findEnergies() {
	for c := range e.channels {
		d := &e.channelData[c]
		for i := range maxBands {
			x := d.spectrum[int(celtBands[i])<<e.size:][:int(celtRanges[i])<<e.size]
			sum := float32(0)
			for _, v := range x {
				sum += float32(v * v)
			}
			d.linearEnergy[i] = sqrt32(sum) + epsilon
			scaleVector(x, 1/d.linearEnergy[i])
			d.energy[i] = max(libm.Log232(d.linearEnergy[i])-celtMeanEnergy[i], silentEnergy)
		}
	}
}

// setWeights selects the number of bits for the frame, the bands that get more bits, and the rotation.
//
// Parameters:
//   - a: the analyzer.
func (e *celtEncoder) setWeights(a *analyzer) {
	s := &a.steps[0]
	var scores [maxBands]float32
	highest, tone := float32(1), float32(0)
	for i := range scores {
		scores[i] = s.stereo[i]
		bandTone := float32(0)
		for c := range e.channels {
			scores[i] += s.change[c][i] + s.tone[c][i] + s.energy[c][i]
			bandTone += s.tone[c][i]
		}
		tone += bandTone
		highest = max(highest, scores[i])
	}
	for i, v := range scores {
		e.boosts[i] = int(float32(v/highest) * 3)
	}
	tone = tone / maxBands / 1333136
	e.spread = int(min(max(math.RoundToEven(float64(tone)), 0), 3))

	rate := float32(float32(a.bitRate)*a.lambda) / float32(SampleRate/a.size)
	e.bits = (min(int(math.RoundToEven(float64(rate))), maxFrameSize*8) + 7) &^ 7
}

// findStereo selects the parameters for stereo sound. It tries all values.
//
// Parameters:
//   - lambda: the weight of the bits.
func (e *celtEncoder) findStereo(lambda float32) {
	if e.channels < 2 {
		return
	}
	best, lowest := maxBands-1, float32(math.MaxFloat32)
	for i := e.endBand; i >= 0; i-- {
		e.intensityBand = i
		if cost := e.cost(lambda); cost < lowest {
			best, lowest = i, cost
		}
	}
	e.intensityBand, e.isDual = best, false
	joint := e.cost(lambda)
	e.isDual = true
	e.isDual = e.cost(lambda) < joint
}

// cost returns a number for the errors and the bits of the frame with the present parameters.
//
// Parameters:
//   - lambda: the weight of the bits.
func (e *celtEncoder) cost(lambda float32) float32 {
	e.trial.reset()
	e.coder = &e.trial
	e.allocate()
	sum := 0
	for i := range maxBands {
		sum = int(float32(sum) + e.bandCost(i, lambda)) // As in FFmpeg, the sum is an integer.
	}
	return float32(sum)
}

// bandCost returns a number for the errors and the bits of a band.
//
// Parameters:
//   - band: the band.
//   - lambda: the weight of the bits.
func (e *celtEncoder) bandCost(band int, lambda float32) float32 {
	start, state := e.trial.tellFraction(), e.trial.encoderState
	size := int(celtRanges[band]) << e.size
	var original, x [2][]float32
	for c := range e.channels {
		original[c] = e.channelData[c].spectrum[int(celtBands[band])<<e.size:][:size]
		x[c] = e.trialBands[c][:size]
		copy(x[c], original[c])
	}

	e.bandLeft = e.bits*byteBits - e.collapseBits - start - 1
	p := part{band: band, blocks: e.blocks, size: e.size, gain: 1, fill: 1<<e.blocks - 1}
	if band < e.codedBands {
		balance := e.left / min(3, e.codedBands-band)
		p.bits = min(max(min(e.bandLeft+1, e.pulses[band]+balance), 0), 1<<14-1)
	}
	if e.isDual {
		p.bits /= 2
		for c := range x {
			e.codePart(p, x[c], nil, nil, e.trialOutput[c][:], e.foldingBand[:])
		}
	} else {
		e.codePart(p, x[0], x[1], nil, e.trialOutput[0][:], e.foldingBand[:])
	}

	distance := float32(0)
	for c := range e.channels {
		sum := float32(0)
		for i, v := range x[c] {
			d := v - original[c][i]
			sum += float32(d * d)
		}
		distance += sqrt32(sum)
	}
	bits := float32(uint32(e.trial.tellFraction()-start)) / 8
	e.trial.encoderState = state
	return float32(float32(lambda*distance) * bits)
}

// findResolutions selects the relation between the time resolution and the frequency resolution for each band. The field
// resolution then contains flags for one of two tables. The result is the table.
//
// Parameters:
//   - s: the step of the frame.
func (e *celtEncoder) findResolutions(s *analysisStep) (table int) {
	base, transient := maxCeltFrame, 0
	if e.isTransient {
		base, transient = shortBlock, 1
	}
	var flags [2][maxBands]int
	var scores [2]float32
	for i := range flags {
		var sizes [2]float32
		for j, change := range celtResolution[e.size][transient][i] {
			if change < 0 {
				sizes[j] = float32(base >> -change)
			} else {
				sizes[j] = float32(base << change)
			}
		}
		for band := range maxBands {
			var score [2]float32
			for c := range e.channels {
				product := float32(s.tone[c][band] * s.change[c][band])
				score[0] += product / sizes[0]
				score[1] += product / sizes[1]
			}
			if math.Abs(float64(score[0]-1)) < math.Abs(float64(score[1]-1)) {
				flags[i][band] = 1
			}
			scores[i] += score[flags[i][band]]
		}
	}
	if scores[0] < scores[1] {
		table = 1
	}
	e.resolution = flags[table]
	return table
}

// writeResolutions writes the flags in the field resolution, and replaces them by the values of the table.
//
// Parameters:
//   - table: the table.
func (e *celtEncoder) writeResolutions(table int) {
	w, cost, transient := &e.writer, 4, 0
	if e.isTransient {
		cost, transient = 2, 1
	}
	selectBits := 0
	if e.size > 0 && w.tell()+cost+1 <= e.bits {
		selectBits = 1
	}
	flag, isChanged := 0, 0
	for _, v := range e.resolution {
		if w.tell()+cost+selectBits <= e.bits {
			// As in FFmpeg, the flag changes if it is already correct. Thus the decoder gets other values.
			if w.flag(flag^1 == v, cost) {
				flag ^= 1
			}
			isChanged |= flag
		}
		cost = 5 - transient
	}
	tables := &celtResolution[e.size][transient]
	if selectBits > 0 && tables[0][isChanged] != tables[1][isChanged] {
		w.flag(table != 0, 1)
	} else {
		table = 0
	}
	for i, v := range e.resolution {
		e.resolution[i] = int(tables[table][v])
	}
}

// writeCoarseEnergy writes the energies with or without a prediction from the last frame. It uses the smaller result.
func (e *celtEncoder) writeCoarseEnergy() {
	w := &e.writer
	start, state := w.tellFraction(), w.encoderState
	e.writeEnergies(true)
	independent := w.tellFraction() - start
	w.encoderState = state
	e.writeEnergies(false)
	if w.tellFraction()-start > independent {
		w.encoderState = state
		e.writeEnergies(true)
	}
}

// writeEnergies writes the energy of each band in steps of 6 dB, and sets the field errors.
//
// Parameters:
//   - isIndependent: do not use the last frame.
func (e *celtEncoder) writeEnergies(isIndependent bool) {
	w, model := &e.writer, &celtEnergyModels[e.size][0]
	if isIndependent {
		model = &celtEnergyModels[e.size][1]
	}
	alpha, beta := celtAlpha[e.size], celtBeta[e.size]
	if w.tell()+3 <= e.bits && w.flag(isIndependent, 3) {
		alpha, beta = 0, 1-4915.0/32768
	}
	var last [2]float32
	for i := range maxBands {
		for c := range e.channels {
			difference := e.channelData[c].energy[i] - last[c] - float32(max(-9, e.lastEnergy[c][i])*alpha)
			change := int(math.RoundToEven(float64(difference)))
			switch left := e.bits - w.tell(); {
			case left >= 15:
				change = w.laplace(change, uint32(model[2*i])<<7, int(model[2*i+1])<<6)
			case left >= 2:
				change = min(max(change, -1), 1)
				number := 2 * change
				if change < 0 {
					number = 1
				}
				w.symbol(number, celtModelTapset)
			case left >= 1:
				change = min(max(change, -1), 0)
				w.flag(change != 0, 1)
			default:
				change = -1
			}
			e.errors[c][i] = float32(change) - difference
			last[c] += float32(beta * float32(change))
		}
	}
}

// writeFineEnergy writes the part of the energies that is smaller than the coarse steps.
func (e *celtEncoder) writeFineEnergy() {
	for i, count := range e.fineBits {
		if count == 0 {
			continue
		}
		for c := range e.channels {
			difference, limit := 0.5-e.errors[c][i], 1<<count
			v := min(max(int(math.Floor(float64(float32(difference*float32(limit))))), 0), limit-1)
			e.writer.raw(uint32(v), count)
			e.errors[c][i] -= 0.5 - float32(float32((float32(v)+0.5)*float32(int(1)<<(14-count)))/16384)
		}
	}
}

// writeFinalEnergy uses the bits that are left at the end of the frame to improve the energies.
func (e *celtEncoder) writeFinalEnergy() {
	w := &e.writer
	for _, isFull := range [2]bool{false, true} {
		for i, count := range e.fineBits {
			if e.bits-w.tell() < e.channels {
				return
			}
			if e.isFineFull[i] != isFull || count >= maxFineBits {
				continue
			}
			for c := range e.channels {
				offset := float32(float32(int(1)<<(13-count)) / 2 / 16384)
				if v := e.errors[c][i]; math.Abs(float64(v+offset)) < math.Abs(float64(v-offset)) {
					w.raw(1, 1)
					e.errors[c][i] += offset
				} else {
					w.raw(0, 1)
					e.errors[c][i] -= offset
				}
			}
		}
	}
}
