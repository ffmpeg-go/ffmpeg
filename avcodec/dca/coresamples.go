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

// Ported to Go from libavcodec/dca_core.c, libavcodec/dca_core.h, libavcodec/dcaadpcm.h and libavcodec/dcadsp.c in FFmpeg 9.1.

package dca

// blockCodeBits contains the number of bits of a code for 4 samples, for the quantizers from 1 to 7.
var blockCodeBits = [8]uint8{0, 7, 10, 12, 13, 15, 17, 19}

// parseBlockCodes reads 8 samples of a quantizer with few levels. Each of the two codes contains 4 samples.
//
// Parameters:
//   - samples: the output.
//   - quantizer: the quantizer, from 1 to 7.
func (c *core) parseBlockCodes(samples *[subbandBlock]int32, quantizer int) error {
	levels := uint32(quantizerLevels[quantizer])
	offset := int32(levels-1) / 2
	size := int(blockCodeBits[quantizer])
	codes := [2]uint32{c.bits.Bits(size), c.bits.Bits(size)}
	for i := range samples {
		code := &codes[i/4]
		samples[i] = int32(*code%levels) - offset
		*code /= levels
	}
	if codes[0]|codes[1] != 0 {
		return invalid("code for a block of samples")
	}
	return nil
}

// parsePlain reads 8 samples without a code.
//
// Parameters:
//   - samples: the output.
//   - quantizer: the quantizer. It must be more than 3.
func (c *core) parsePlain(samples *[subbandBlock]int32, quantizer int) {
	for i := range samples {
		samples[i] = c.bits.Signed(quantizer - 3)
	}
}

// parseSamples reads 8 samples of a subband.
//
// Parameters:
//   - samples: the output.
//   - quantizer: the quantizer.
//   - ch: the channel.
//
// The result usesBook is true if the samples have a codebook, which can have its own correction of the scale factor.
func (c *core) parseSamples(samples *[subbandBlock]int32, quantizer int, ch *channel) (usesBook bool, err error) {
	if quantizer == 0 {
		*samples = [subbandBlock]int32{}
		return false, nil
	}
	if quantizer <= len(selectorBooks) {
		if i := ch.books[quantizer-1]; i < selectorBooks[quantizer-1] {
			book := books().samples[quantizer-1][i]
			for i := range samples {
				samples[i] = c.bits.VLC(book)
			}
			return true, nil
		}
		if quantizer <= 7 {
			return false, c.parseBlockCodes(samples, quantizer)
		}
	}
	c.parsePlain(samples, quantizer)
	return false, nil
}

// stepSize returns the step size of a quantizer.
//
// Parameters:
//   - quantizer: the quantizer.
func (c *core) stepSize(quantizer int) int32 {
	const lossless = 3
	if c.BitRate == lossless {
		return losslessSteps[quantizer]
	}
	return lossySteps[quantizer]
}

// dequantizer converts the codes of a quantizer to samples.
type dequantizer struct {
	factor int64
	bits   uint // The number of bits after the point.
}

// newDequantizer makes a dequantizer.
//
// Parameters:
//   - step, scale: the step size and the scale factor.
func newDequantizer(step, scale int32) dequantizer {
	factor, shift := int64(step)*int64(scale), 0
	if factor > 1<<23 { // The scale has a maximum of 22 bits.
		shift = logarithm(uint32(factor>>23)) + 1
	}
	return dequantizer{factor >> shift, uint(max(22-shift, 0))}
}

// sample returns the sample for a code.
//
// Parameters:
//   - code: the code.
func (d dequantizer) sample(code int32) int32 { return limit(round(int64(code)*d.factor, d.bits)) }

// parseSubframeSamples reads the samples of a group of channels for one subframe.
//
// Parameters:
//   - index: the number of the subframe.
//   - part, first: refer to parseChannels.
//   - position: the position of the samples in the subbands.
//   - low: the position of the samples in the low-frequency channel.
func (c *core) parseSubframeSamples(index int, part corePart, first, position, low int) error {
	r, parts := &c.bits, c.parts[index]
	count := parts * subbandBlock
	if position+count > historySize+c.Blocks {
		return invalid("number of samples")
	}
	if r.Left() < 0 {
		return invalid("size of the DTS frame")
	}
	for i := first; i < c.count; i++ {
		ch := &c.channels[i]
		for band := ch.vectorStart; band < ch.subbands; band++ {
			vector, scale := &highBandVectors[r.Bits(10)], ch.scales[band][0]
			samples := c.samples.band(i, band)[position:][:count]
			for j := range samples {
				samples[j] = limit((int32(vector[j])*scale + 1<<3) >> 4)
			}
		}
	}
	if n := 2 * c.low64s(part) * parts; n > 0 {
		if err := c.parseLow(c.lowSamples[low : low+n]); err != nil {
			return err
		}
	}

	for i := range parts {
		start := position + i*subbandBlock
		for j := first; j < c.count; j++ {
			if err := c.parseChannelSamples(j, index, i, start); err != nil {
				return err
			}
		}
		if err := c.parseSync(i == parts-1); err != nil {
			return err
		}
	}

	for i := first; i < c.count; i++ {
		c.predict(&c.samples, i, 0, position, count)
	}
	for i := first; i < c.count; i++ {
		c.joinSubbands(&c.samples, i, position, count)
	}
	return nil
}

// parseLow reads the samples of the low-frequency channel for one subframe.
//
// Parameters:
//   - samples: the output.
func (c *core) parseLow(samples []int32) error {
	for i := range samples {
		samples[i] = c.bits.Signed(8)
	}
	index := int(c.bits.Bits(8))
	if index >= len(scaleFactors7) {
		return invalid("scale factor of the low-frequency channel")
	}
	const step = 4697620 // 0.035, with 27 bits after the point.
	scale := multiply(step, scaleFactors7[index], 23)
	for i, v := range samples {
		samples[i] = limit(v * scale >> 4)
	}
	return nil
}

// parseChannelSamples reads 8 samples of each subband of a channel.
//
// Parameters:
//   - i: the channel.
//   - subframe, part: the number of the subframe and that of its part.
//   - position: the position of the samples in the subbands.
func (c *core) parseChannelSamples(i, subframe, part, position int) error {
	if c.bits.Left() < 0 {
		return invalid("size of the DTS frame")
	}
	ch := &c.channels[i]
	transitions := &ch.transitions[subframe]
	var codes [subbandBlock]int32
	for band, quantizer := range ch.allocation[:ch.vectorStart] {
		usesBook, err := c.parseSamples(&codes, int(quantizer), ch)
		if err != nil {
			return err
		}
		samples := (*[subbandBlock]int32)(c.samples.band(i, band)[position:])
		if quantizer == 0 {
			*samples = codes
			continue
		}
		scale := ch.scales[band][0]
		if t := int(transitions[band]); t > 0 && part >= t {
			scale = ch.scales[band][1]
		}
		if usesBook {
			scale = limit(int32(int64(ch.adjustments[quantizer-1]) * int64(scale) >> 22))
		}
		d := newDequantizer(c.stepSize(int(quantizer)), scale)
		for j, code := range codes {
			samples[j] = d.sample(code)
		}
	}
	return nil
}

// parseSync reads the synchronization word after a part of a subframe, if there is one.
//
// Parameters:
//   - isLast: true for the last part of the subframe.
func (c *core) parseSync(isLast bool) error {
	if (isLast || c.hasAllSyncs) && c.bits.Bits(16) != 0xFFFF {
		return invalid("synchronization word of the samples")
	}
	return nil
}

// predict adds the prediction to the samples of the subbands that use it.
//
// Parameters:
//   - s: the subbands.
//   - i: the channel.
//   - start: the first subband.
//   - position, count: the position and the number of the samples.
func (c *core) predict(s *subbands, i, start, position, count int) {
	ch := &c.channels[i]
	for band := start; band < ch.subbands; band++ {
		if !ch.isPredicted[band] {
			continue
		}
		coefficients := &predictors[ch.predictor[band]]
		samples := s.band(i, band)[position-historySize:][:historySize+count]
		for ; len(samples) > historySize; samples = samples[1:] {
			samples[historySize] = limit(samples[historySize] + predictSample(coefficients, (*[historySize]int32)(samples)))
		}
	}
}

// predictSample returns the prediction for a sample of a subband.
//
// Parameters:
//   - coefficients: the coefficients of the predictor.
//   - last: the samples before the present one. The last sample is at the end.
func predictSample(coefficients *[historySize]int16, last *[historySize]int32) int32 {
	sum := int64(last[3])*int64(coefficients[0]) + int64(last[2])*int64(coefficients[1]) +
		int64(last[1])*int64(coefficients[2]) + int64(last[0])*int64(coefficients[3])
	return limit(round(sum, 13))
}

// joinSubbands copies the high subbands of a different channel and changes their level.
//
// Parameters:
//   - s: the subbands.
//   - i: the channel that has no samples of its own in these subbands.
//   - position, count: the position and the number of the samples.
func (c *core) joinSubbands(s *subbands, i, position, count int) {
	ch := &c.channels[i]
	if ch.joint == 0 {
		return
	}
	for band := ch.subbands; band < c.channels[ch.joint-1].subbands; band++ {
		scale := ch.jointScales[band]
		dst, src := s.band(i, band)[position:][:count], s.band(ch.joint-1, band)[position:][:count]
		for j, v := range src {
			dst[j] = limit(multiply(v, scale, 17))
		}
	}
}
