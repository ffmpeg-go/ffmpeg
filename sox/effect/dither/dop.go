// DSD over PCM
// Copyright (c) 2015 Mans Rullgard <mans@mansr.com>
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

// Ported to Go from src/dop.c in sox_ng 14.9.0.1.

package dither

import (
	"errors"

	"github.com/avsuite-go/ffmpeg/sox/effect"
)

func init() {
	effect.Register(&effect.Descriptor{Name: "dop", New: effect.NoArguments(func() effect.Effect { return dop{} })})
}

// dop is the effect "dop". It puts 16 samples with one bit in each sample with 24 bits.
type dop struct{}

// Start implements [effect.Effect].
func (dop) Start(c *effect.Context) ([]effect.Processor, error) {
	if c.In.Precision != 1 {
		return nil, errors.New("the input must have a precision of one bit. Use the effect \"sdm\" before")
	}
	c.Out.Precision = 24
	c.Out.Rate = c.In.Rate / packedBits
	if c.In.Length != effect.UnknownLength {
		c.KeepLength()
		c.Out.Length = (c.In.Frames() + packedBits - 1) / packedBits * int64(c.In.Channels)
	}
	return effect.Together(&packer{words: make([]uint32, c.In.Channels), marker: 0x05}), nil
}

// packedBits is the number of input samples in each output sample.
const packedBits = 16

// packer puts the bits together.
type packer struct {
	words  []uint32 // The bits of each channel.
	count  int      // The number of bits.
	marker uint32   // The byte before the bits. It changes with each word.
}

// Flow implements [effect.Processor].
func (p *packer) Flow(in, out []int32) (read, written int, err error) {
	channels := len(p.words)
	for ; read < len(in) && written < len(out); read += channels {
		for i, v := range in[read:][:channels] {
			if v > 0 {
				p.words[i] |= 1 << (23 - p.count)
			}
		}
		if p.count++; p.count == packedBits {
			written += p.store(out[written:], 0)
		}
	}
	return read, written, nil
}

// store writes a word for each channel.
//
// Parameters:
//   - out: the destination.
//   - silence: the bits to add.
func (p *packer) store(out []int32, silence uint32) int {
	for i, word := range p.words {
		out[i] = int32(word | silence | p.marker<<24)
	}
	clear(p.words)
	p.count = 0
	p.marker ^= 0xFF
	return len(p.words)
}

// Drain implements [effect.Drainer].
func (p *packer) Drain(out []int32) (int, error) {
	if p.count == 0 {
		return 0, nil
	}
	return p.store(out, 0xFFFF00>>p.count&0x696900), nil
}
