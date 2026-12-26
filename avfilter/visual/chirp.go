// Fourier transform for a range of frequencies
// Copyright (c) 2012-2013 Clément Bœsch
// Copyright (c) 2013 Rudolf Polzer <divverent@xonotic.org>
// Copyright (c) 2015 Paul B Mahol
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

// Ported to Go from libavfilter/avf_showspectrum.c in FFmpeg 9.1.

package visual

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// chirpTransform calculates the spectrum between two frequencies. It uses the method of Bluestein: a convolution of the
// sound with a wave whose frequency increases.
type chirpTransform struct {
	size             int
	before, after    []tx.Complex[float32] // The factors before and after the convolution.
	chirp            []tx.Complex[float32] // The spectrum of the wave.
	forward, inverse *tx.Transform[float32]
	work             []tx.Complex[float32]
}

// newChirpTransform makes a transform.
//
// Parameters:
//   - size: the number of samples. The transform has half this number of frequencies.
//   - start, stop: the frequencies.
//   - rate: the sample rate.
func newChirpTransform(size, start, stop, rate int) (c *chirpTransform, err error) {
	full := 2 * size
	c = &chirpTransform{size: size, work: make([]tx.Complex[float32], full), chirp: make([]tx.Complex[float32], full)}
	if c.forward, err = tx.New[float32](tx.FFT, full, false, 1, 0); err != nil {
		return nil, err
	}
	if c.inverse, err = tx.New[float32](tx.FFT, full, true, 1, 0); err != nil {
		return nil, err
	}
	step := float32(2 * math.Pi * float64(stop-start) / float64(float32(rate)) / float64(size/2-1))
	first := float32(2 * math.Pi * float64(start) / float64(float32(rate)))
	angle := func(n int) float32 { return float32(float32(n*n) / 2 * step) }
	turn := func(a float32) tx.Complex[float32] { return tx.Complex[float32]{Re: libm.Cos32(a), Im: libm.Sin32(a)} }
	for n := range size / 2 {
		c.work[n] = turn(angle(n))
	}
	for n := full - size; n < full; n++ {
		c.work[n] = turn(angle(full - n))
	}
	c.forward.Complex(c.chirp, c.work, 1)
	c.before, c.after = make([]tx.Complex[float32], size), make([]tx.Complex[float32], size/2)
	for n := range c.before {
		c.before[n] = turn(float32(float32(n)*first) + float32(angle(n)))
		c.before[n].Im = -c.before[n].Im
	}
	for n := range c.after {
		c.after[n] = turn(angle(n))
		c.after[n].Im = -c.after[n].Im
	}
	return c, nil
}

// transform calculates the spectrum.
//
// Parameters:
//   - dst: the spectrum. It must have two values for each sample, but only the first ones have a result.
//   - samples: the samples.
//   - window: the factors for the samples.
func (c *chirpTransform) transform(dst []tx.Complex[float32], samples, window []float32) {
	clear(c.work)
	for n, factor := range c.before {
		c.work[n] = multiply(factor, tx.Complex[float32]{Re: samples[n] * window[n]})
	}
	c.forward.Complex(dst, c.work, 1)
	scale := float32(len(c.work))
	for n, factor := range c.chirp {
		v := multiply(dst[n], factor)
		c.work[n] = tx.Complex[float32]{Re: v.Re / scale, Im: v.Im / scale}
	}
	c.inverse.Complex(dst, c.work, 1)
	for n, factor := range c.after {
		dst[n] = multiply(factor, dst[n])
	}
}

// multiply returns the product of two complex numbers.
//
// Parameters:
//   - a, b: the numbers.
func multiply(a, b tx.Complex[float32]) tx.Complex[float32] {
	return tx.Complex[float32]{
		Re: float32(a.Re*b.Re) - float32(a.Im*b.Im),
		Im: float32(a.Im*b.Re) + float32(a.Re*b.Im),
	}
}
