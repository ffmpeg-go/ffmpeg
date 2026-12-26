// Copyright (C) 2016 foo86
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

// Ported to Go from libavcodec/dca_lbr.c in FFmpeg 9.1.

package dca

import "github.com/avsuite-go/ffmpeg/internal/bitio"

// pairDecoder reads the chunks of a pair of channels.
type pairDecoder struct {
	*express
	*expressPair
	first    *expressChannel
	channels []*expressChannel // The first channel and, if there is one, the second channel.
}

// pair returns the decoder for a pair of channels.
//
// Parameters:
//   - i: the number of the pair.
func (e *express) pair(i int) *pairDecoder {
	p := &pairDecoder{express: e, expressPair: &e.pairs[i], first: &e.channels[2*i]}
	p.channels = append(p.channels, p.first)
	if 2*i+1 < e.count {
		p.channels = append(p.channels, &e.channels[2*i+1])
	}
	return p
}

// second returns the second channel, or nil.
func (p *pairDecoder) second() *expressChannel {
	if len(p.channels) > 1 {
		return p.channels[1]
	}
	return nil
}

// parseScales reads the scale factors of one position in the first grid. The result is false after an error. If the chunk is
// too short, the rest of the scale factors stays zero.
//
// Parameters:
//   - scales: the output.
func (p *pairDecoder) parseScales(scales *[8]uint8) bool {
	const reserve, last = 20, 7
	b := littleBooks()
	if !p.enough(reserve) {
		return true
	}
	v := p.symbol(b.firstAmplitude)
	for i := 0; i < last; {
		scales[i] = uint8(v)
		if !p.enough(reserve) {
			return true
		}
		distance := p.symbol(b.approximate) + 1
		if distance > last-i {
			return false
		}
		if !p.enough(reserve) {
			return true
		}
		change := -int(bitio.Unzigzag(uint32(p.symbol(b.amplitude)))) // The lowest bit is 1 for a positive number.
		for j := 1; j < distance; j++ {
			scales[i+j] = uint8(v + change*j/distance)
		}
		v += change
		i += distance
	}
	scales[last] = uint8(v)
	return true
}

// parseAverage reads an average of the third grid.
func (p *pairDecoder) parseAverage() int8 {
	return int8(p.symbol(littleBooks().average) - gridOffset)
}

// parseGrid reads the first grid, the averages of the third grid, and the levels for mono subbands. The result is false after
// an error.
//
// Parameters:
//   - data: the chunk.
func (p *pairDecoder) parseGrid(data []byte) bool {
	if len(data) == 0 {
		return true
	}
	p.bits = bitio.NewLittleReader(data)
	r, second := &p.bits, p.second()
	for i := 2; i <= int(grid1ForSubband[p.subbands-1]); i++ {
		if !p.parseScales(&p.first.grid1[i]) {
			return false
		}
		if second != nil && int(scaleFactorForGrid1[i]) < p.monoStart && !p.parseScales(&second.grid1[i]) {
			return false
		}
	}
	if r.Left() < 1 {
		return true // There is a stream with this condition.
	}
	for i := range p.subbands - loneSubbands {
		p.first.averages[i] = p.parseAverage()
		if second != nil {
			if i+loneSubbands < p.monoStart {
				second.averages[i] = p.parseAverage()
			} else {
				second.averages[i] = p.first.averages[i]
			}
		}
	}
	if r.Left() < 0 {
		return false
	}
	if second == nil || !p.enough(8) {
		return true
	}
	offsets := [2]int{int(r.Bits(4)), int(r.Bits(4))}
	for i := range (p.subbands - p.monoStart + 3) / 4 {
		for j, c := range p.channels {
			for k := 1; k < len(c.stereo[i]); k++ {
				c.stereo[i][k] = p.parseStereo(offsets[j])
			}
		}
	}
	p.hasStereo = r.Left() >= 0
	return true
}

// parseStereo reads a code for stereoLevels.
//
// Parameters:
//   - offset: the number to add to the code.
func (p *pairDecoder) parseStereo(offset int) uint8 {
	v := p.symbol(littleBooks().stereo) + offset
	change := v >> 1
	if v&1 == 0 {
		change = -change
	}
	if code := neutral + change; code >= 0 && code < len(stereoLevels) {
		return uint8(code)
	}
	return neutral
}

// parseSecondGrid reads the values of the first and the third grid for the mono subbands of the second channel. The result is
// false after an error.
func (p *pairDecoder) parseSecondGrid() bool {
	second := p.second()
	for i := 2; i <= int(grid1ForSubband[p.subbands-1]); i++ {
		if int(scaleFactorForGrid1[i]) >= p.monoStart && !p.parseScales(&second.grid1[i]) {
			return false
		}
	}
	for i := max(p.monoStart-loneSubbands, 0); i < p.subbands-loneSubbands; i++ {
		if !p.enough(20) {
			return true
		}
		second.averages[i] = p.parseAverage()
	}
	return true
}

// parseThirdGrid reads the scale factors of a subband in the third grid.
//
// Parameters:
//   - subband: the subband.
//   - isMono: true to read only the values of the second channel for a mono subband. False to read all other values.
func (p *pairDecoder) parseThirdGrid(subband int, isMono bool) {
	i := subband - loneSubbands
	for j, c := range p.channels {
		if (j > 0 && subband >= p.monoStart) != isMono || c.hasGrid3>>i&1 != 0 {
			continue
		}
		for k := range c.grid3[i] {
			if !p.enough(20) {
				return
			}
			c.grid3[i][k] = int8(p.symbol(littleBooks().grid3) - gridOffset)
		}
		c.hasGrid3 |= 1 << i
	}
}

// parseFineGrid reads the quantizers of the subbands and the samples of the first two subbands. The result is false after an
// error.
//
// Parameters:
//   - data: the chunk.
func (p *pairDecoder) parseFineGrid(data []byte) bool {
	if len(data) == 0 {
		return true
	}
	p.bits = bitio.NewLittleReader(data)
	profile := int(p.bits.Bits(8))
	largest, level, slope := profile&7, profile>>3&7, profile>>6
	var quantizers [expressBands]uint8
	rate := p.sampleRate >> (p.size - p.narrowSize)
	for i := range p.subbands {
		frequency := i * rate / p.subbands
		switch v := 18000/(12*frequency/1000+100+40*slope) + 20*level; {
		case v <= 95:
			quantizers[i] = 1
		case v <= 140:
			quantizers[i] = 2
		case v <= 180:
			quantizers[i] = 3
		case v <= 230:
			quantizers[i] = 4
		default:
			quantizers[i] = 5
		}
	}
	p.quantizers = quantizers
	for i, j := range subbandOrders[largest] {
		p.quantizers[i] = quantizers[j]
	}

	p.parsePredictors(0, 2)
	if !p.parseSubbands(0, 2, false) {
		return false
	}
	for i := range 2 {
		for _, c := range p.channels {
			if !p.parseScales(&c.grid1[i]) {
				return false
			}
		}
	}
	return true
}

// parsePredictors reads the coefficients of the predictors. The first two subbands have two sets.
//
// Parameters:
//   - start, end: the first subband and the one after the last one.
func (p *pairDecoder) parsePredictors(start, end int) {
	for subband := start; subband < end; subband++ {
		sets := 1
		if subband < 2 {
			sets = 2
		}
		for _, c := range p.channels {
			if !p.enough(4 * 8 * sets) {
				return
			}
			for i := range sets {
				set := &c.predictors[p.number&1][subband][i]
				for j := range set {
					addReflection(set[:j+1], reflectionLevels[p.bits.Bits(4)])
				}
			}
		}
	}
}

// reflectionLevels contains the reflection coefficients for the codes: sin((i-8)*Pi/17) for i<8, and sin((i-8)*Pi/15).
var reflectionLevels = [16]float32{
	-0.995734176295034521871191178905, -0.961825643172819070408796290732, -0.895163291355062322067016499754,
	-0.798017227280239503332805112796, -0.673695643646557211712691912426, -0.526432162877355800244607799141,
	-0.361241666187152948744714596184, -0.183749517816570331574408839621, 0.0, 0.207911690817759337101742284405,
	0.406736643075800207753985990341, 0.587785252292473129168705954639, 0.743144825477394235014697048974,
	0.866025403784438646763723170753, 0.951056516295153572116439333379, 0.994521895368273336922691944981,
}

// addReflection adds a reflection coefficient to the coefficients of a predictor.
//
// Parameters:
//   - set: the coefficients. The function sets the last one.
//   - r: the reflection coefficient.
func addReflection(set []float32, r float32) {
	n := len(set) - 1
	for i := range (n + 1) / 2 {
		a, b := set[i], set[n-1-i]
		set[i] = a + float32(r*b)
		set[n-1-i] = b + float32(r*a)
	}
	set[n] = r
}

// parseSecondScales reads the second grid, which has a high resolution for the time.
//
// Parameters:
//   - start, end: the first position in the grid and the one after the last one.
//   - isMono: refer to parseThirdGrid.
func (p *pairDecoder) parseSecondScales(start, end int, isMono bool) {
	r := &p.bits
	for i := start; i < min(end, int(grid2ForSubband[p.subbands-1])+1); i++ {
		for j, c := range p.channels {
			scales := &c.grid2[i]
			if (j > 0 && int(scaleFactorForGrid2[i]) >= p.monoStart) != isMono {
				if !isMono {
					*scales = p.first.grid2[i]
				}
				continue
			}
			for k := 0; k < len(scales); k += 8 {
				if r.Left() < 1 {
					clear(scales[k:])
					break
				}
				part := scales[k : k+8]
				if !r.Flag() {
					clear(part)
					continue
				}
				for n := range part {
					if !p.enough(20) {
						break
					}
					part[n] = uint8(p.symbol(littleBooks().grid2))
				}
			}
		}
	}
}

// parseSamples1 reads the samples of the subbands 2 to 5. The result is false after an error.
//
// Parameters:
//   - data: the chunk.
func (p *pairDecoder) parseSamples1(data []byte) bool {
	p.bits = bitio.NewLittleReader(data)
	p.parsePredictors(2, 3)
	if !p.parseSubbands(2, 4, false) {
		return false
	}
	p.parseSecondScales(0, 1, false)
	return p.parseSubbands(4, 6, false)
}

// parseSamples2 reads the samples of the other subbands.
//
// Parameters:
//   - data: the chunk.
func (p *pairDecoder) parseSamples2(data []byte) {
	if len(data) == 0 {
		return
	}
	p.bits = bitio.NewLittleReader(data)
	p.parseSecondScales(1, 3, false)
	if !p.parseSubbands(6, p.monoEnd, false) {
		return
	}
	if p.second() != nil {
		if !p.parseSecondGrid() {
			return
		}
		p.parseSecondScales(0, 3, true)
	}
	p.parseSubbands(p.monoStart, p.subbands, true)
}

// parseSubbands reads the samples of some subbands. The result is false after an error.
//
// Parameters:
//   - start, end: the position of the first subband and the one after the last one.
//   - isMono: true to read the second channel of the mono subbands.
func (p *pairDecoder) parseSubbands(start, end int, isMono bool) bool {
	const firstOrdered = 6 // The subbands before this one have a constant position.
	r, second := &p.bits, p.second()
	for i := start; i < end; i++ {
		subband := i
		switch {
		case i < firstOrdered:
		case isMono && i < p.monoEnd:
			subband = int(p.indexes[i])
		default:
			if !p.enough(28) {
				return true
			}
			subband = max(int(r.Bits(p.narrowSize+3)), firstOrdered)
			p.indexes[i] = uint8(subband)
		}
		if subband >= p.subbands {
			return false
		}

		if i == 12 {
			for j := loneSubbands; j < p.gridEnd; j++ {
				p.parseThirdGrid(j, isMono)
			}
		} else if i < 12 && subband >= loneSubbands {
			p.parseThirdGrid(subband, isMono)
		}

		if second != nil {
			if !p.enough(20) {
				return true
			}
			if !isMono || subband >= p.monoEnd {
				p.sides[subband] = uint8(r.Bits(8))
			}
			if isMono && subband >= p.monoStart {
				p.swaps[subband] = uint8(r.Bits(8))
			}
		}

		quantizer := p.quantizers[i]
		if quantizer == 0 {
			return false
		}
		if i < p.monoEnd && subband >= p.monoStart {
			if !isMono {
				p.parseChannel(p.first, subband, quantizer, false)
			} else if second != nil {
				p.parseChannel(second, subband, quantizer, true)
			}
			continue
		}
		for _, c := range p.channels {
			p.parseChannel(c, subband, quantizer, false)
		}
	}
	return true
}

// parseChannel reads the samples of a subband in one channel. Random numbers replace the missing samples.
//
// Parameters:
//   - c: the channel.
//   - subband: the subband.
//   - quantizer: the type of the quantizer.
//   - isMono: true if the subband is mono, thus the data is optional.
func (p *pairDecoder) parseChannel(c *expressChannel, subband int, quantizer uint8, isMono bool) {
	if !p.enough(20) {
		return
	}
	r := &p.bits
	samples := c.samples[subband][expressHistory:]
	isSparse := r.Flag()
	n := 0
	switch {
	case quantizer == 1:
		for ; n < expressSamples && r.Left() >= 8; n += 8 {
			code := r.Bits(8)
			for i := range 8 {
				samples[n+i] = residual2A[code>>i&1]
			}
		}
	case quantizer == 2 && isSparse:
		for ; n < expressSamples && r.Left() >= 2; n++ {
			samples[n] = 0
			if r.Flag() {
				samples[n] = residual2B[r.Bits(1)]
			}
		}
	case quantizer == 2:
		n = parsePacked(r, samples, 8, 5, residual3[:])
	case quantizer == 3:
		n = parsePacked(r, samples, 7, 3, residual5[:])
	case quantizer == 4:
		for ; n < expressSamples && r.Left() >= 6; n++ {
			samples[n] = residual8[r.VLC(littleBooks().residual)]
		}
	default:
		for ; n < expressSamples && r.Left() >= 4; n++ {
			samples[n] = residual16[r.Bits(4)]
		}
	}
	if isMono && r.Left() < 20 {
		return
	}
	for ; n < expressSamples; n++ {
		samples[n] = p.randomSample(subband)
	}
	c.present |= 1 << subband
}

// parsePacked reads samples from codes that contain some digits of a number. The result is the number of samples.
//
// Parameters:
//   - r: the reader.
//   - samples: the output. It must have space for one full code after the last sample.
//   - size: the number of bits of a code.
//   - digits: the number of digits in a code. The first digit has the highest value.
//   - levels: the sample for each digit. Its length is the base of the number.
func parsePacked(r *bitio.LittleReader, samples []float32, size, digits int, levels []float32) (n int) {
	base := len(levels)
	for ; n < expressSamples && r.Left() >= size; n += digits {
		code := int(r.Bits(size))
		for i := digits - 1; i >= 0; i-- {
			samples[n+i] = levels[code%base]
			code /= base
		}
		if code > 0 { // The code is too large.
			clear(samples[n : n+digits])
		}
	}
	return n
}

// randomSample returns a random number.
//
// Parameters:
//   - subband: the subband, which selects the level.
func (e *express) randomSample(subband int) float32 {
	e.random = e.random*1103515245 + 12345
	return float32(e.random) * e.noise[subband]
}
