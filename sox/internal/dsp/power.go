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

package dsp

import (
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// PowerMeter calculates the power of the frequencies of blocks of any length. If the length is not a power of 2, it uses the
// method of Bluestein, which changes the transform to a convolution. The length of the convolution is a power of 2.
type PowerMeter struct {
	fft   *FFT
	chirp []float64 // Complex numbers with an increasing frequency.
	turn  []float64 // The transform of the opposite of the chirp.
	work  []float64
	plain bool // The length is a power of 2, thus chirp and turn are not necessary.
}

// NewPowerMeter returns a meter. Only one goroutine can use it at the same time.
//
// Parameters:
//   - n: the length of the blocks, at least 2.
func NewPowerMeter(n int) *PowerMeter {
	if n&(n-1) == 0 {
		return &PowerMeter{fft: NewFFT(n), work: make([]float64, n), plain: true}
	}
	size := 2 << bits.Len(uint(n+n/2)) // Two values for each complex number.
	m := &PowerMeter{fft: NewFFT(size), chirp: make([]float64, 2*n), turn: make([]float64, size), work: make([]float64, size)}
	for i := range n {
		angle := math.Pi * float64(i*i%(2*n)) / float64(n)
		re, im := libm.Cos(angle), libm.Sin(angle)
		m.chirp[2*i], m.chirp[2*i+1] = re, im
		if i <= n/2 { // The other frequencies are not necessary, and their values could overlap the values below.
			m.turn[2*i], m.turn[2*i+1] = re, -im
		}
		if i > 0 {
			m.turn[size-2*i], m.turn[size-2*i+1] = re, -im
		}
	}
	m.fft.Complex(m.turn)
	scale := 2 / float64(size)
	for i := range m.turn {
		m.turn[i] *= scale
	}
	return m
}

// Add adds the power of each frequency, from 0 to half of the sample rate, to a list.
//
// Parameters:
//   - power: the list. It has n/2+1 values.
//   - signal: the block.
func (m *PowerMeter) Add(power, signal []float64) {
	work := m.work
	if m.plain {
		copy(work, signal)
		m.fft.Real(work)
		last := len(power) - 1
		power[0] += float64(work[0] * work[0])
		for i := 1; i < last; i++ {
			power[i] += float64(work[2*i]*work[2*i]) + float64(work[2*i+1]*work[2*i+1])
		}
		power[last] += float64(work[1] * work[1])
		return
	}
	clear(work[2*len(signal):])
	for i, v := range signal {
		work[2*i], work[2*i+1] = v*m.chirp[2*i], v*m.chirp[2*i+1]
	}
	m.fft.Complex(work)
	for i := 0; i < len(work); i += 2 {
		a, b, c, d := work[i], work[i+1], m.turn[i], m.turn[i+1]
		work[i], work[i+1] = float64(a*c)-float64(b*d), float64(a*d)+float64(b*c)
	}
	m.fft.InverseComplex(work)
	for i := range power {
		power[i] += float64(work[2*i]*work[2*i]) + float64(work[2*i+1]*work[2*i+1])
	}
}
