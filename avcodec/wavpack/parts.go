// WavPack lossless audio decoder
// Copyright (c) 2006,2011 Konstantin Shishkov
// Copyright (c) 2020 David Bryant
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

// Ported to Go from libavcodec/wavpack.c in FFmpeg 9.1.

package wavpack

import (
	"fmt"
	"slices"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// readParts reads all parts of a block. It ignores the parts with an incorrect size if the C version does the same.
//
// Parameters:
//   - data: the parts.
func (b *block) readParts(data []byte) error {
	for len(data) >= 2 {
		id, size := data[0], int(data[1])
		data = data[2:]
		if id&partHasLongSize != 0 {
			if len(data) < 2 {
				return nil
			}
			size |= int(data[0])<<8 | int(data[1])<<16
			data = data[2:]
		}
		size *= 2 // The size is in units of 2 bytes.
		if size > len(data) || size == 0 && id&partHasOddSize != 0 {
			return nil
		}
		part := data[:size]
		data = data[size:]
		if id&partHasOddSize != 0 {
			part = part[:size-1]
		}
		if err := b.readPart(id&partMask, part); err != nil {
			return err
		}
	}
	return nil
}

// readPart reads one part of a block.
//
// Parameters:
//   - id: the type of the part.
//   - data: the contents.
func (b *block) readPart(id byte, data []byte) error {
	r := bitio.NewLittleReader(data)
	logarithm := func() int32 { return exp(int16(r.Bits(16))) }
	channels := b.codedChannels()
	switch id {
	case partTerms:
		b.readTerms(data)
	case partWeights:
		if count := len(data) / channels; b.hasTerms && count <= len(b.terms) {
			for i := range count {
				t := &b.terms[len(b.terms)-1-i]
				for ch := range channels {
					w := r.Bits(8)
					t.weights[ch] = int32(int8(w)) << 3
					if t.weights[ch] > 0 {
						t.weights[ch] += (t.weights[ch] + 64) >> 7
					}
				}
			}
			b.hasWeights = true
		}
	case partHistory:
		if b.hasTerms {
			b.readHistory(&r, logarithm)
			b.hasHistory = true
		}
	case partEntropy:
		if len(data) == 6*channels {
			for ch := range channels {
				for i := range 3 {
					b.residual.channels[ch].medians[i] = logarithm()
				}
			}
			b.hasEntropy = true
		}
	case partHybrid:
		list := b.residual.channels[:channels]
		if b.residual.hasBitRate {
			for ch := range list {
				list[ch].slowLevel = logarithm()
			}
		}
		for ch := range list {
			list[ch].bitRate = r.Bits(16) << 16
		}
		for ch := range list { // These numbers are zero if they are not in the data.
			list[ch].bitRateDelta = uint32(logarithm())
		}
		b.hasHybrid = true
	case partInteger:
		if len(data) == 4 {
			b.integer.read(data, b)
		}
	case partFloat:
		const largestShift = 31
		if len(data) == 4 && data[1] <= largestShift {
			b.float = floatFormat{flags: data[0], shift: data[1], largestExponent: int32(data[2])}
			b.hasFloat = true
		}
	case partSamples:
		b.residual.LittleReader = r
		b.hasSamples = true
	case partExtraBits:
		if len(data) > 4 {
			r.Skip(32) // A check of the samples.
			b.extraBits, b.hasExtraBits = r, true
		}
	case partDSD:
		return b.readDSD(data)
	case partChannels:
		return b.readChannels(&r, len(data))
	case partSampleRate:
		if len(data) != 3 {
			return fmt.Errorf("incorrect sample rate: %w", avutil.ErrInvalidData)
		}
		b.sampleRate = int(r.Bits(24))
	}
	return nil
}

// readTerms reads the types of the steps of the prediction. The last step comes first.
//
// Parameters:
//   - data: one byte for each step.
func (b *block) readTerms(data []byte) {
	if len(data) > maxTerms {
		b.terms = b.terms[:0]
		return
	}
	b.terms = slices.Grow(b.terms[:0], len(data))[:len(data)]
	for i, v := range data {
		b.terms[len(data)-1-i] = term{kind: int(v&0x1F) - 5, delta: int32(v >> 5)}
	}
	b.hasTerms = true
}

// readHistory reads the samples before the block.
//
// Parameters:
//   - r: the data. It can end before the last step of the prediction.
//   - logarithm: reads one sample.
func (b *block) readHistory(r *bitio.LittleReader, logarithm func() int32) {
	channels := b.codedChannels()
	for i := len(b.terms) - 1; i >= 0 && r.Left() > 0; i-- {
		t := &b.terms[i]
		switch {
		case t.kind > maxDistance:
			for ch := range channels {
				t.history[ch][0], t.history[ch][1] = logarithm(), logarithm()
			}
		case t.kind < 0:
			t.history[0][0], t.history[1][0] = logarithm(), logarithm()
		default:
			for j := range t.kind {
				for ch := range channels {
					t.history[ch][j] = logarithm()
				}
			}
		}
	}
}

// readChannels reads the number of channels and their loudspeakers.
//
// Parameters:
//   - r: the data.
//   - size: the number of bytes.
func (b *block) readChannels(r *bitio.LittleReader, size int) error {
	if size <= 1 {
		return audiodec.ErrChannels
	}
	channels := int(r.Bits(8))
	switch size {
	case 2, 3, 4, 5:
		b.mask = uint64(r.Bits(8 * (size - 1)))
	case 6, 7:
		r.Skip(8)
		channels |= int(r.Bits(8)&0xF) << 8
		channels++
		b.mask = uint64(r.Bits(8 * (size - 3)))
	}
	b.channels = channels
	return nil
}

// readDSD reads the start of Direct Stream Digital audio.
//
// Parameters:
//   - data: the contents of the part.
func (b *block) readDSD(data []byte) error {
	if len(data) < 2 {
		return nil
	}
	rate, mode := data[0], int(data[1])
	if rate > 30 || mode != dsdRaw && mode != dsdFast && mode != dsdHigh {
		return audiodec.ErrPacket
	}
	b.rateFactor, b.mode, b.hasDSD, b.dsd.data = 1<<rate, mode, true, data[2:]
	return nil
}
