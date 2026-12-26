// Lagged Fibonacci PRNG
// Copyright (c) 2008 Michael Niedermayer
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

// Ported to Go from libavutil/lfg.c and libavutil/lfg.h in FFmpeg 9.1.

// Package lfg contains the generator of pseudorandom numbers that codecs and filters use. The numbers are the same as in
// FFmpeg, because they have an effect on the output.
package lfg

import (
	"crypto/md5"
	"encoding/binary"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avutil/crc"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// Generator is a lagged Fibonacci generator. Make it with [New] or [FromData].
type Generator struct {
	state [64]uint32
	index uint32
}

// New makes a generator.
//
// Parameters:
//   - seed: the number that selects the sequence.
func New(seed uint32) Generator {
	var g Generator
	var block [md5.Size]byte
	for i := 8; i < len(g.state); i += 4 {
		binary.LittleEndian.PutUint32(block[:], seed)
		block[4] = byte(i)
		block = md5.Sum(block[:])
		for j := range 4 {
			g.state[i+j] = binary.LittleEndian.Uint32(block[4*j:])
		}
	}
	return g
}

// FromData makes a generator whose sequence depends on data.
//
// Parameters:
//   - data: the data.
func FromData(data []byte) Generator {
	var g Generator
	check, start := bits.ReverseBytes32(1), 0 // FFmpeg keeps this check in the opposite order of bytes.
	for i := range g.state {
		end := (i + 1) * len(data) / len(g.state)
		check = crc.IEEE32.Update(check, data[start:end])
		g.state[i] = bits.ReverseBytes32(check)
		start = end
	}
	return g
}

// Next returns the next number.
func (g *Generator) Next() uint32 {
	i := g.index
	v := g.state[(i-24)&63] + g.state[(i-55)&63]
	g.state[i&63] = v
	g.index++
	return v
}

// Gaussian returns two numbers with a normal distribution. The variance is 1.
func (g *Generator) Gaussian() (first, second float64) {
	const step = 2.0 / math.MaxUint32
	for {
		first, second = float64(step*float64(g.Next()))-1, float64(step*float64(g.Next()))-1
		if w := float64(first*first) + float64(second*second); w < 1 {
			w = math.Sqrt(-2 * libm.Log(w) / w)
			return first * w, second * w
		}
	}
}
