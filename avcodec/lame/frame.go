// LAME, encoder of the frames
// Copyright (c) 1999-2000 Mark Taylor
// Copyright (c) 2000-2005 Takehiro Tominaga
// Copyright (c) 2000-2017 Robert Hegemann
// Copyright (c) 2000-2005 Gabriel Bouvigne
// Copyright (c) 2000-2004 Alexander Leidinger
// Copyright (c) 2001 John Dahlstrom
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

// Ported to Go from libmp3lame/encoder.c and libmp3lame/lame.c in LAME 3.100.

package lame

const (
	encoderDelay    = 576                             // The number of samples of silence that the decoder gets first.
	filterDelay     = 48                              // The part of it that is not in the buffer: the delay of the MDCT.
	endDelay        = 1152                            // The number of samples that the encoder needs after the last one.
	analysisSamples = longTransform - transformOffset // The model needs this number of samples after the start of the next granule.
)

// compressor converts samples to the bytes of the frames. It is lame_internal_flags in LAME.
type compressor struct {
	*quantizer
	model  *psychoModel
	filter subbandFilter
	output bitstream

	samples [2][]float32 // The samples that the next frames need.
	pending int          // The number of samples that are not in a frame yet, with endDelay.
	primed  bool         // The filter has its first samples.

	// The size of a frame with a constant bit rate can have a fraction of a byte. Thus some frames have one more byte.
	fraction, missing int

	entropies [19]float32 // The sums of the perceptual entropies of the last frames.
}

// newCompressor makes a compressor.
//
// Parameters:
//   - r: the selections of the user.
func newCompressor(r request) (*compressor, error) {
	s, err := newSettings(r)
	if err != nil {
		return nil, err
	}
	c := &compressor{quantizer: newQuantizer(s), model: newPsychoModel(s), output: bitstream{settings: s}, pending: encoderDelay + endDelay}
	if s.control == constantRate {
		c.fraction = (s.version + 1) * 72000 * s.bitRate % s.sampleRate
		c.missing = c.fraction
	}
	for i := range s.channels {
		c.samples[i] = make([]float32, encoderDelay-filterDelay, 4*granuleSize)
	}
	for i := range c.entropies {
		c.entropies[i] = float32(700 * s.granules * s.channels)
	}
	return c, nil
}

// frameSize returns the number of samples in a frame.
func (c *compressor) frameSize() int { return granuleSize * c.granules }

// add encodes samples. It is lame_encode_buffer_sample_t in LAME.
//
// Parameters:
//   - samples: the number of samples of each channel.
//   - convert: this function writes the samples of a channel.
func (c *compressor) add(samples int, convert func(channel int, out []float32)) {
	for i := range c.channels {
		at := len(c.samples[i])
		c.samples[i] = append(c.samples[i], make([]float32, samples)...)
		out := c.samples[i][at:]
		convert(i, out)
		for j := range out {
			out[j] *= c.scale
		}
	}
	c.pending += samples
	start := 0
	for ; len(c.samples[0])-start >= c.frameSize()+analysisSamples; start += c.frameSize() {
		var frame [2][]float32
		for i := range c.channels {
			frame[i] = c.samples[i][start:]
		}
		c.encodeFrame(&frame)
		c.pending -= c.frameSize()
	}
	for i := range c.channels {
		c.samples[i] = c.samples[i][:copy(c.samples[i], c.samples[i][start:])]
	}
}

// flush encodes the samples that remain, and completes the last frames. It is lame_encode_flush in LAME.
func (c *compressor) flush() {
	if c.pending == 0 {
		return
	}
	size := c.frameSize()
	left := c.pending - endDelay
	padding := size - left%size
	if padding < granuleSize {
		padding += size
	}
	for range (left + padding) / size {
		c.add(size+analysisSamples-len(c.samples[0]), func(int, []float32) {})
	}
	c.pending = 0
	c.output.flush()
}

// prime gives the filter the samples before the first frame. It is lame_encode_frame_init in LAME.
//
// Parameters:
//   - samples: refer to encodeFrame.
func (c *compressor) prime(samples *[2][]float32) {
	var before [2][]float32
	for i := range c.channels {
		before[i] = make([]float32, c.frameSize()+granuleSize+filterSize)
		copy(before[i][c.frameSize():], samples[i][:filterStart+granuleSize])
		for j := range c.granules {
			c.parts[j][i].blockType = blockShort
		}
	}
	c.filter.analyze(c.quantizer, &before)
	c.primed = true
}

// encodeFrame encodes one frame. It is lame_encode_mp3_frame in LAME.
//
// Parameters:
//   - samples: the samples of each channel. There are more samples than in the frame, because the parts of the encoder have
//     different delays.
func (c *compressor) encodeFrame(samples *[2][]float32) {
	if !c.primed {
		c.prime(samples)
	}
	c.missing -= c.fraction
	if c.padding = c.missing < 0; c.padding {
		c.missing += c.sampleRate
	}

	var analyses [2]granuleAnalysis
	loudness := float32(0)
	for i := range c.granules {
		var part [2][]float32
		for j := range c.channels {
			part[j] = samples[j][granuleSize*(i+1)-transformOffset:]
		}
		a := &analyses[i]
		c.model.analyze(&part, c.quiet.loudness, c.maskFactor, a)
		loudness = max(loudness, a.loudness)
		for j := range c.channels {
			c.parts[i][j].blockType = a.blockType
		}
	}
	if c.channels == 2 {
		loudness *= 0.5
	}
	c.quiet.adapt(loudness * c.quietLoudness)
	c.filter.analyze(c.quantizer, samples)

	f := c.selectChannels(&analyses)
	if c.control != variableRate {
		c.smoothEntropies(&f.entropies)
	}
	c.loop.quantize(c.quantizer, f)
	c.output.writeFrame(c.quantizer, f.midSide)
}

// selectChannels selects the left and right channels, or the mid and side channels.
//
// Parameters:
//   - analyses: the results of the psychoacoustic model for each granule.
func (c *compressor) selectChannels(analyses *[2]granuleAnalysis) *frame {
	f := &frame{sideShare: [2]float32{.5, .5}}
	if c.joint() {
		var leftRight, midSide float32
		for i := range c.granules {
			a := &analyses[i]
			for j := range 2 {
				leftRight += a.entropies[j]
				midSide += a.entropies[2+j]
			}
			if f.sideShare[i] = a.energies[2] + a.energies[3]; f.sideShare[i] > 0 {
				f.sideShare[i] = a.energies[3] / f.sideShare[i]
			}
		}
		f.midSide = midSide <= leftRight
	}
	first := 2 * btoi(f.midSide)
	for i := range analyses {
		f.masks[i] = analyses[i].masks[first:]
		f.entropies[i] = [2]float32(analyses[i].entropies[first:])
	}
	return f
}

// entropyFilter contains one half of a symmetric filter, without its center.
var entropyFilter = [9]float32{
	-0.0207887 * 5, -0.0378413 * 5, -0.0432472 * 5, -0.031183 * 5, 7.79609e-18 * 5, 0.0467745 * 5, 0.10091 * 5, 0.151365 * 5,
	0.187098 * 5,
}

// smoothEntropies divides the entropies of a frame by the mean value of the last frames.
//
// Parameters:
//   - entropies: the entropies. The function changes them.
func (c *compressor) smoothEntropies(entropies *[2][2]float32) {
	last := len(c.entropies) - 1
	copy(c.entropies[:], c.entropies[1:])
	sum := float32(0)
	for i := range c.granules {
		for _, v := range entropies[i][:c.channels] {
			sum += v
		}
	}
	c.entropies[last] = sum
	mean := c.entropies[last/2]
	for i, factor := range entropyFilter {
		mean += float32((c.entropies[i] + c.entropies[last-i]) * factor)
	}
	factor := float32(670*5*c.granules*c.channels) / mean
	for i := range c.granules {
		for j := range c.channels {
			entropies[i][j] *= factor
		}
	}
}
