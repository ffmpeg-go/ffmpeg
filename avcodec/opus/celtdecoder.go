// CELT decoder of Opus
// Copyright (c) 2012 Andrew D'Addesio
// Copyright (c) 2013-2014 Mozilla Corporation
// Copyright (c) 2016 Rostislav Pehlivanov <atomnuker@gmail.com>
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

// Ported to Go from libavcodec/opus/dec_celt.c and libavcodec/opus/dsp.c in FFmpeg 9.1.

package opus

import (
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	celtHistory = 1024         // The number of samples to keep for the pitch filter.
	deemphasis  = 0.8500061035 // The factor of the filter at the end of the decoder.
)

// pitchFilter contains the parameters of the filter that makes the pitch clearer.
type pitchFilter struct {
	period int
	gains  [3]float32
}

// celtOutput contains the data that the decoder keeps for one channel.
type celtOutput struct {
	lastEnergy [2][maxBands]float32 // The energies of the last two frames.
	// buffer contains the samples of the frames before this one, those of this frame, and the start of the next frame.
	buffer          [celtHistory + maxCeltFrame + shortBlock/2]float32
	previous, pitch pitchFilter
	emphasis        float32 // The last sample.
}

// celtDecoder decodes the part of a stream for all types of sound.
type celtDecoder struct {
	celtFrame
	reader         *rangeDecoder
	outputChannels int
	output         [2]celtOutput
	transforms     [4]*tx.Transform[float32]
	isFlushed      bool
}

// newCeltDecoder makes a decoder.
//
// Parameters:
//   - channels: the number of channels of the output.
//   - keepPhase: true to ignore the flag that the channels have opposite signs.
func newCeltDecoder(channels int, keepPhase bool) (*celtDecoder, error) {
	d := &celtDecoder{outputChannels: channels}
	d.keepPhase = keepPhase
	for i := range d.transforms {
		var err error
		if d.transforms[i], err = tx.New[float32](tx.MDCT, shortBlock<<i, true, -1.0/32768, 0); err != nil {
			return nil, err
		}
	}
	d.flush()
	return d, nil
}

// flush prepares for a frame that does not follow the last one.
func (d *celtDecoder) flush() {
	if d.isFlushed {
		return
	}
	for i := range d.output {
		o := &d.output[i]
		*o = celtOutput{}
		for j := range maxBands {
			o.lastEnergy[0][j], o.lastEnergy[1][j] = silentEnergy, silentEnergy
		}
		d.channelData[i].energy = [maxBands]float32{}
	}
	d.seed = 0
	d.isFlushed = true
}

// decode decodes a frame.
//
// Parameters:
//   - r: the reader. The caller already called startRaw.
//   - output: the function writes the samples of each channel there.
//   - channels: the number of channels in the frame.
//   - size: the number of samples: 120, 240, 480 or 960.
//   - startBand, endBand: the bands in the frame.
func (d *celtDecoder) decode(r *rangeDecoder, output [2][]float32, channels, size, startBand, endBand int) {
	d.coder, d.reader, d.isFlushed = r, r, false
	d.channels, d.startBand, d.endBand = channels, startBand, endBand
	d.bits = r.rawBytes * 8
	d.size = bits.Len(uint(size/shortBlock)) - 1
	for i := range d.channelData[:channels] {
		c := &d.channelData[i]
		c.spectrum, c.collapseMasks = [maxCeltFrame]float32{}, [maxBands]uint8{}
	}

	consumed := r.tell()
	isSilent := consumed >= d.bits || consumed == 1 && r.flag(false, 15)
	if isSilent {
		consumed = d.bits
		r.total += d.bits - r.tell()
	}
	pitch, consumed := d.readPitchFilter(consumed)
	d.isTransient = d.size != 0 && consumed+3 <= d.bits && r.flag(false, 3)
	d.blocks = 1
	if d.isTransient {
		d.blocks = 1 << d.size
	}

	if channels == 1 {
		first, second := &d.channelData[0].energy, &d.channelData[1].energy
		for i, v := range second {
			first[i] = max(first[i], v)
		}
	}
	d.readCoarseEnergy()
	d.readResolutions()
	d.allocate()
	d.readFineEnergy()
	d.codeBands()
	hasCollapse := d.collapseBits > 0 && r.raw(0, 1) != 0
	d.readFinalEnergy()

	for i := range channels {
		if hasCollapse {
			d.fillCollapsed(i)
		}
		c := &d.channelData[i]
		for band := startBand; band < endBand; band++ {
			level := c.energy[band] + celtMeanEnergy[band]
			x := c.spectrum[int(celtBands[band])<<d.size:][:int(celtRanges[band])<<d.size]
			scaleVector(x, libm.Exp232(min(level, 32)))
		}
	}
	d.makeSamples(output, size, isSilent, pitch)
	d.saveEnergy()
	d.seed = r.width
}

// readPitchFilter reads the parameters of the filter for the pitch.
//
// Parameters:
//   - consumed: the number of bits up to now.
//
// The results are the parameters, and the new number of bits.
func (d *celtDecoder) readPitchFilter(consumed int) (pitchFilter, int) {
	r := d.reader
	var p pitchFilter
	if d.startBand != 0 || consumed+16 > d.bits {
		return p, consumed
	}
	if r.flag(false, 1) {
		octave := int(r.uniform(0, 6))
		period := 16<<octave + int(r.raw(0, 4+octave)) - 1
		gain := float32(0.09375 * float32(r.raw(0, 3)+1))
		taps := 0
		if r.tell()+2 <= d.bits {
			taps = r.symbol(0, celtModelTapset)
		}
		p.period = max(period, minPitchPeriod)
		for i, v := range celtTaps[taps] {
			p.gains[i] = gain * v
		}
	}
	return p, r.tell()
}

// readCoarseEnergy reads the energy of each band in steps of 6 dB. The last frame and the last band give a prediction.
func (d *celtDecoder) readCoarseEnergy() {
	r := d.reader
	alpha, beta, model := celtAlpha[d.size], celtBeta[d.size], &celtEnergyModels[d.size][0]
	if r.tell()+3 <= d.bits && r.flag(false, 3) {
		// This frame does not use the last one.
		alpha, beta, model = 0, 1-4915.0/32768, &celtEnergyModels[d.size][1]
	}
	var last [2]float32
	for i := range maxBands {
		for j := range d.channels {
			energy := &d.channelData[j].energy[i]
			if i < d.startBand || i >= d.endBand {
				*energy = 0
				continue
			}
			change := -1
			switch left := d.bits - r.tell(); {
			case left >= 15:
				change = r.laplace(uint32(model[2*i])<<7, int(model[2*i+1])<<6)
			case left >= 2:
				v := r.symbol(0, celtModelTapset)
				change = v>>1 ^ -(v & 1)
			case left >= 1:
				if change = 0; r.flag(false, 1) {
					change = -1
				}
			}
			*energy = float32(max(-9, *energy)*alpha) + last[j] + float32(change)
			last[j] += float32(beta * float32(change))
		}
	}
}

// readFineEnergy reads the part of the energies that is smaller than the coarse steps.
func (d *celtDecoder) readFineEnergy() {
	for i := d.startBand; i < d.endBand; i++ {
		count := d.fineBits[i]
		if count == 0 {
			continue
		}
		for j := range d.channels {
			v := float32(d.reader.raw(0, count)) + 0.5
			d.channelData[j].energy[i] += float32(v*float32(int(1)<<(14-count))/16384) - 0.5
		}
	}
}

// readFinalEnergy uses the bits that are left at the end of the frame to improve the energies.
func (d *celtDecoder) readFinalEnergy() {
	left := d.bits - d.reader.tell()
	for _, isFull := range [2]bool{false, true} {
		for i := d.startBand; i < d.endBand && left >= d.channels; i++ {
			if d.isFineFull[i] != isFull || d.fineBits[i] >= maxFineBits {
				continue
			}
			for j := range d.channels {
				v := float32(d.reader.raw(0, 1)) - 0.5
				d.channelData[j].energy[i] += float32(v * float32(int(1)<<(13-d.fineBits[i])) / 16384)
				left--
			}
		}
	}
}

// readResolutions reads the changes of the resolution for each band.
func (d *celtDecoder) readResolutions() {
	r := d.reader
	cost, transient := 4, 0
	if d.isTransient {
		cost, transient = 2, 1
	}
	consumed, selectBits := r.tell(), 0
	if d.size != 0 && consumed+cost+1 <= d.bits {
		selectBits = 1
	}
	flag, isChanged := 0, 0
	for i := d.startBand; i < d.endBand; i++ {
		if consumed+cost+selectBits <= d.bits {
			if r.flag(false, cost) {
				flag ^= 1
			}
			consumed = r.tell()
			isChanged |= flag
		}
		d.resolution[i] = flag
		cost = 5 - transient
	}
	tables, table := &celtResolution[d.size][transient], 0
	if selectBits > 0 && tables[0][isChanged] != tables[1][isChanged] && r.flag(false, 1) {
		table = 1
	}
	for i := d.startBand; i < d.endBand; i++ {
		d.resolution[i] = int(tables[table][d.resolution[i]])
	}
}

// fillCollapsed puts noise in the short blocks without pulses. Without the noise, the sound has holes.
//
// Parameters:
//   - channel: the channel.
func (d *celtDecoder) fillCollapsed(channel int) {
	c := &d.channelData[channel]
	for i := d.startBand; i < d.endBand; i++ {
		width := int(celtRanges[i])
		x := c.spectrum[int(celtBands[i])<<d.size:][:width<<d.size]
		depth := (1 + d.pulses[i]) / len(x)
		threshold := libm.Exp232(float32(-1 - float64(0.125*float64(depth))))

		last := [2]float32{d.output[channel].lastEnergy[0][i], d.output[channel].lastEnergy[1][i]}
		if d.channels == 1 {
			last[0] = max(last[0], d.output[1].lastEnergy[0][i])
			last[1] = max(last[1], d.output[1].lastEnergy[1][i])
		}
		change := max(0, c.energy[i]-min(last[0], last[1]))
		// Short blocks do not have the same energy as long ones.
		level := libm.Exp232(1 - change)
		if d.size == 3 {
			level = float32(float64(level) * math.Sqrt2)
		}
		level = min(threshold, level) * (1 / sqrt32(float32(len(x))))
		isChanged := false
		for block := range 1 << d.size {
			if c.collapseMasks[i]>>block&1 != 0 {
				continue
			}
			isChanged = true
			for j := range width {
				v := -level
				if d.random()&0x8000 != 0 {
					v = level
				}
				x[j<<d.size+block] = v
			}
		}
		if isChanged {
			normalize(x, 1)
		}
	}
}

// makeSamples converts the spectra to samples.
//
// Parameters:
//   - output: refer to decode.
//   - size: the number of samples.
//   - isSilent: true if all samples are zero.
//   - pitch: the new parameters of the filter for the pitch.
func (d *celtDecoder) makeSamples(output [2][]float32, size int, isSilent bool, pitch pitchFilter) {
	first, second := &d.channelData[0], &d.channelData[1]
	isMixed := d.outputChannels < d.channels
	if isMixed {
		audiodsp.MulAdd.Best(first.spectrum[:size], second.spectrum[:size], 1)
	} else if d.outputChannels > d.channels {
		copy(second.spectrum[:size], first.spectrum[:size])
	}
	if isSilent {
		for i := range d.channelData {
			c := &d.channelData[i]
			for j := range c.energy {
				c.energy[j] = silentEnergy
			}
			c.spectrum = [maxCeltFrame]float32{}
		}
	}

	transform, blockSize := d.transforms[d.size], size/d.blocks
	if d.isTransient {
		transform = d.transforms[0]
	}
	for i := range d.outputChannels {
		o := &d.output[i]
		for j := range d.blocks {
			block := o.buffer[celtHistory+j*blockSize:]
			transform.Real(block[shortBlock/2:][:blockSize], d.channelData[i].spectrum[j:], d.blocks)
			audiodsp.Overlap.Best(block[:shortBlock], block[:shortBlock/2], block[shortBlock/2:shortBlock], celtWindow[:])
		}
		samples := o.buffer[celtHistory:][:size]
		if isMixed {
			audiodsp.Scale.Best(samples, samples, 0.5)
		}
		o.applyPitch(size, pitch)

		last := o.emphasis
		for j, v := range o.buffer[celtHistory-size : celtHistory] {
			last = v + float32(last*deemphasis)
			output[i][j] = last
		}
		if size := math.Abs(float64(last)); !(size >= 0x1p-126 && size <= math.MaxFloat32) {
			last = 0
		}
		o.emphasis = last
	}
}

// applyPitch applies the filter for the pitch to a frame, and moves the samples to the history. The filter with the new
// parameters starts at the second short block.
//
// Parameters:
//   - size: the number of samples.
//   - next: the new parameters.
func (o *celtOutput) applyPitch(size int, next pitchFilter) {
	o.changePitch(celtHistory)
	o.previous, o.pitch = o.pitch, next
	if size > shortBlock {
		o.changePitch(celtHistory + shortBlock)
		if start := celtHistory + 2*shortBlock; o.pitch.gains[0] > epsilon && size > 2*shortBlock {
			filterPitch.Best(o.buffer[start-o.pitch.period-2:celtHistory+size], o.pitch.period+2, &o.pitch.gains)
		}
		o.previous = o.pitch
	}
	copy(o.buffer[:], o.buffer[size:][:celtHistory+shortBlock/2])
}

// changePitch applies the filter to a short block. The parameters change during the block.
//
// Parameters:
//   - start: the position of the block.
func (o *celtOutput) changePitch(start int) {
	from, to := &o.previous, &o.pitch
	if from.gains[0] == 0 && to.gains[0] == 0 {
		return
	}
	x := o.buffer[:]
	for i, w := range celtWindowSquare {
		n := start + i
		old, last := n-from.period, n-to.period
		// As in FFmpeg, only a part of the calculation has 64 bits.
		fall := 1 - float64(w)
		sum := float64(fall*float64(from.gains[0])) * float64(x[old])
		sum = float64(sum) + float64(float64(fall*float64(from.gains[1]))*float64(x[old-1]+x[old+1]))
		sum = float64(sum) + float64(float64(fall*float64(from.gains[2]))*float64(x[old-2]+x[old+2]))
		sum += float64(float32(float32(w*to.gains[0]) * x[last]))
		sum += float64(float32(float32(w*to.gains[1]) * (x[last-1] + x[last+1])))
		sum += float64(float32(float32(w*to.gains[2]) * (x[last-2] + x[last+2])))
		x[n] = float32(float64(x[n]) + sum)
	}
}

// filterPitch adds the samples of the last period to the present ones. The parameters are:
//   - x: the samples. The function changes the samples after the history.
//   - history: the number of samples before those. It is the period plus 2, and at least 17.
//   - gains: the factors of the filter with 5 symmetrical taps.
var filterPitch = kernel.New(filterPitchPlain)

// filterPitchPlain is the plain version of [filterPitch].
func filterPitchPlain(x []float32, history int, gains *[3]float32) {
	g0, g1, g2 := gains[0], gains[1], gains[2]
	for i := range len(x) - history {
		p := x[i:][:5]
		x[i+history] += float32(g0*p[2]) + float32(g1*(p[1]+p[3])) + float32(g2*(p[4]+p[0]))
	}
}

// saveEnergy keeps the energies for the next frames.
func (d *celtDecoder) saveEnergy() {
	if d.channels == 1 {
		d.channelData[1].energy = d.channelData[0].energy
	}
	for i := range d.output {
		energy, last := &d.channelData[i].energy, &d.output[i].lastEnergy
		if d.isTransient {
			for j, v := range energy {
				last[0][j] = min(last[0][j], v)
			}
		} else {
			last[1], last[0] = last[0], *energy
		}
		for j := range energy {
			if j < d.startBand || j >= d.endBand {
				last[0][j], energy[j] = silentEnergy, 0
			}
		}
	}
}
