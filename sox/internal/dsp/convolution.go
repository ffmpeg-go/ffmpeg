// Abstract effect: dft filter     Copyright (c) 2008 robs@users.sourceforge.net
// Effect: change sample rate  Copyright (c) 2008,12 robs@users.sourceforge.net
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

// Ported to Go from src/dft_filter.c and src/rate.c in sox_ng 14.9.0.1.

package dsp

import (
	"math"
	"math/bits"
)

// Convolution is a FIR filter that operates on the spectrum. It can also change the sample rate by a ratio of two small
// integers. More than one [Convolver] can use it.
type Convolution struct {
	up, down int // The factors for the sample rate.
	taps     int
	postPeak int
	spectrum []float64 // The spectrum of the coefficients. Its length is the length of the blocks.

	// If a factor is a power of 2, the change of the rate also operates on the spectrum.
	repeat   bool // Repeat the spectrum of the input to increase the rate.
	decimate int  // Remove the higher frequencies: the logarithm of the factor.
}

// NewConvolution makes a filter that does not change the sample rate.
//
// Parameters:
//   - h: the coefficients.
//   - postPeak: the number of coefficients after the peak. It is the delay to remove.
func NewConvolution(h []float64, postPeak int) *Convolution {
	return NewResampling(h, postPeak, 1, 1, false)
}

// NewResampling makes a filter that changes the sample rate.
//
// Parameters:
//   - h, postPeak: refer to [NewConvolution].
//   - up, down: the factors to increase and to decrease the rate. If up is a power of 2, postPeak must be a multiple of it.
//   - complete: true if the filter removes all frequencies that the lower rate cannot have.
func NewResampling(h []float64, postPeak, up, down int, complete bool) *Convolution {
	// The length is about four times that of the filter, rounded to a power of 2.
	size := 1 << max(10, int(math.Log(float64(len(h)))/math.Log(2)+2.77))
	c := &Convolution{up: up, down: down, taps: len(h), postPeak: postPeak, spectrum: make([]float64, size)}
	for i, v := range h {
		c.spectrum[(i+size-len(h)+1)&(size-1)] = v / float64(size) * 2 * float64(up)
	}
	NewFFT(size).Real(c.spectrum)
	c.repeat = up > 1 && up&(up-1) == 0
	if complete && (down == 2 || down == 4) {
		c.decimate = bits.TrailingZeros(uint(down))
	}
	return c
}

// Size returns the length of the blocks.
func (c *Convolution) Size() int { return len(c.spectrum) }

// Convolver sends a signal through a [Convolution].
type Convolver struct {
	*Convolution
	FIFO[float64]
	zeros int // The number of zeros before the first sample of the subsequent block, if the rate increases.
	skip  int // The number of samples to remove at the start of the subsequent block, if the rate decreases.
}

// NewConvolver makes a filter for one channel.
func (c *Convolution) NewConvolver() *Convolver {
	v := &Convolver{Convolution: c, zeros: c.postPeak % c.up}
	v.Zeros(c.postPeak / c.up)
	return v
}

// Process filters the complete blocks in the queue of the convolver.
//
// Parameters:
//   - out: gets the output.
func (c *Convolver) Process(out *FIFO[float64]) {
	size := len(c.spectrum)
	overlap := c.taps - 1
	for c.zeros+c.up*c.Len() >= size {
		steps := size - overlap - c.zeros + c.up - 1
		block := out.Extend(size)
		c.load(block, steps)
		c.Next(steps / c.up)

		if c.decimate > 0 {
			NewFFT(size >> c.decimate).InverseReal(c.multiplyLow(block))
			out.Trim(((1<<c.decimate-1)*size + overlap) >> c.decimate)
			continue
		}
		multiplySpectrum(block, c.spectrum)
		block[1] *= c.spectrum[1]
		NewFFT(size).InverseReal(block)
		valid := size - overlap
		if c.down > 1 {
			from, n := c.skip, 0
			for ; from < valid; from += c.down {
				block[n] = block[from]
				n++
			}
			c.skip, valid = from-valid, n
		}
		out.Trim(size - valid)
	}
}

// load writes the spectrum of the subsequent block of the input.
//
// Parameters:
//   - block: the destination.
//   - steps: the number of output samples for which the input moves, plus the factor, minus 1.
func (c *Convolver) load(block []float64, steps int) {
	in := c.Peek()
	size := len(block)
	switch {
	case c.repeat:
		part := size / c.up
		copy(block, in[:part])
		NewFFT(part).Real(block)
		// The spectrum repeats itself, and the second half of each period is the reflection of the first half.
		for i := part + 2; i < 2*part; i += 2 {
			block[i], block[i+1] = block[2*part-i], -block[2*part-i+1]
		}
		block[part], block[part+1] = block[1], 0
		block[1] = block[0]
		for n := 2 * part; n < size; n *= 2 {
			copy(block[n:], block[:n])
			block[n+1] = 0
		}
		return
	case c.up == 1:
		copy(block, in)
	default:
		clear(block)
		for i, n := c.zeros, 0; i < size; i += c.up {
			block[i] = in[n]
			n++
		}
		c.zeros = c.up - 1 - steps%c.up
	}
	NewFFT(size).Real(block)
}

// multiplyLow multiplies the lower part of a spectrum by the filter, and returns this part.
//
// Parameters:
//   - block: the spectrum.
func (c *Convolver) multiplyLow(block []float64) []float64 {
	n := len(block) >> c.decimate
	low, w := block[:n], c.spectrum
	multiplySpectrum(low, w)
	low[1] = float64(w[n]*block[n]) - float64(w[n+1]*block[n+1])
	return low
}

// multiplySpectrum multiplies a spectrum by a different one. It does not change the last frequency, which is in a[1].
//
// Parameters:
//   - a: the spectrum to change.
//   - b: the other one.
func multiplySpectrum(a, b []float64) {
	b = b[:len(a)]
	a[0] *= b[0]
	for i := 3; i < len(a) && i < len(b); i += 2 {
		re, im := a[i-1], a[i]
		a[i-1] = float64(b[i-1]*re) - float64(b[i]*im)
		a[i] = float64(b[i]*re) + float64(b[i-1]*im)
	}
}
