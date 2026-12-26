// Copyright (C) 2003 Epic Games (written by Jean-Marc Valin)
// Copyright (C) 2004-2006 Epic Games
//
// Redistribution and use in source and binary forms, with or without
// modification, are permitted provided that the following conditions are
// met:
//
// 1. Redistributions of source code must retain the above copyright notice,
// this list of conditions and the following disclaimer.
//
// 2. Redistributions in binary form must reproduce the above copyright
// notice, this list of conditions and the following disclaimer in the
// documentation and/or other materials provided with the distribution.
//
// 3. The name of the author may not be used to endorse or promote products
// derived from this software without specific prior written permission.
//
// THIS SOFTWARE IS PROVIDED BY THE AUTHOR ``AS IS'' AND ANY EXPRESS OR
// IMPLIED WARRANTIES, INCLUDING, BUT NOT LIMITED TO, THE IMPLIED WARRANTIES
// OF MERCHANTABILITY AND FITNESS FOR A PARTICULAR PURPOSE ARE
// DISCLAIMED. IN NO EVENT SHALL THE AUTHOR BE LIABLE FOR ANY DIRECT,
// INDIRECT, INCIDENTAL, SPECIAL, EXEMPLARY, OR CONSEQUENTIAL DAMAGES
// (INCLUDING, BUT NOT LIMITED TO, PROCUREMENT OF SUBSTITUTE GOODS OR
// SERVICES; LOSS OF USE, DATA, OR PROFITS; OR BUSINESS INTERRUPTION)
// HOWEVER CAUSED AND ON ANY THEORY OF LIABILITY, WHETHER IN CONTRACT,
// STRICT LIABILITY, OR TORT (INCLUDING NEGLIGENCE OR OTHERWISE) ARISING IN
// ANY WAY OUT OF THE USE OF THIS SOFTWARE, EVEN IF ADVISED OF THE
// POSSIBILITY OF SUCH DAMAGE.

// Ported to Go from libspeexdsp/preprocess.c in SpeexDSP 1.2.1.

// Package speex reduces the noise in speech and controls its level. It is a port of a part of the library SpeexDSP.
//
// The calculations agree with the C library to the last bit. They thus use numbers with 32 bits, but the square roots, the
// exponentials and some sums have 64 bits.
package speex

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// Preprocessor processes the frames of one channel. The frames overlap by one half, thus the output has a delay of one frame.
type Preprocessor struct {
	size      int // The number of samples in a frame, which is also the number of frequencies.
	count     int // The number of frames until now, up to 20000.
	transform *transform
	window    []float32

	previous []float32 // The previous frame of the input.
	tail     []float32 // The second half of the previous result.
	work     []float32 // The signal or the spectrum of two frames.
	power    []float32 // The power of the frequencies, and then of the bands.

	noise  noiseMeter
	filter filter
	level  *levelControl
}

// New returns a preprocessor.
//
// Parameters:
//   - size: the number of samples in a frame.
//   - rate: the sample rate.
//   - level: the level of the output, from 1 to 32768.
//   - attenuation: the maximum attenuation of the noise in dB.
func New(size, rate int, level float32, attenuation int) *Preprocessor {
	b := newBank(rate, size)
	return &Preprocessor{
		size: size, transform: newTransform(2 * size), window: newWindow(2 * size),
		previous: make([]float32, size), tail: make([]float32, size), work: make([]float32, 2*size),
		power:  make([]float32, size+bandCount),
		noise:  newNoiseMeter(b, size),
		filter: newFilter(b, size, attenuation),
		level:  newLevelControl(size, rate, level),
	}
}

// newWindow returns the window for the analysis and for the synthesis. The sum of the squares of two windows that overlap is 1.
//
// Parameters:
//   - n: the number of values.
func newWindow(n int) []float32 {
	w := make([]float32, n)
	for i := range w {
		x := float32(4*float32(i)) / float32(n)
		outside := false
		switch {
		case x < 1:
		case x < 2:
			x, outside = 2-x, true
		case x < 3:
			x, outside = x-2, true
		default:
			x = 2 - x + 2
		}
		half := .5 - float64(.5*libm.Cos(float64(.5*math.Pi*float64(float32(1.271903*x)))))
		v := float32(half * half)
		if outside {
			v = 1 - v
		}
		w[i] = sqrt(v)
	}
	return w
}

// sqrt returns the square root.
//
// Parameters:
//   - x: the value.
func sqrt(x float32) float32 { return float32(math.Sqrt(float64(x))) }

// Process reduces the noise of a frame and controls its level.
//
// Parameters:
//   - samples: the samples of the frame. They receive the output.
func (p *Preprocessor) Process(samples []int16) {
	p.count = min(p.count+1, 20000)
	p.analyze(samples)
	p.noise.update(p.power, p.count)
	speech := p.filter.update(p.power, p.noise.level, p.count == 1)

	n, gains := p.size, p.filter.result
	p.work[0] *= gains[0]
	for i := 1; i < n; i++ {
		p.work[2*i-1] *= gains[i]
		p.work[2*i] *= gains[i]
	}
	p.work[2*n-1] *= gains[n-1]
	scale(p.work, p.level.update(p.power[:n], speech, p.count))

	p.transform.backward(p.work)
	p.level.limit(p.work)
	p.synthesize(samples)
}

// scale multiplies values by a factor.
//
// Parameters:
//   - values: the values.
//   - factor: the factor.
func scale(values []float32, factor float32) {
	for i := range values {
		values[i] *= factor
	}
}

// analyze calculates the spectrum of the previous frame and this frame, and its power.
//
// Parameters:
//   - samples: the samples of this frame.
func (p *Preprocessor) analyze(samples []int16) {
	n := p.size
	unit := float32(1 / float64(2*n))
	for i, v := range samples {
		now := float32(v)
		p.work[i] = unit * float32(p.previous[i]*p.window[i])
		p.work[n+i] = unit * float32(now*p.window[n+i])
		p.previous[i] = now
	}
	p.transform.forward(p.work)
	p.power[0] = p.work[0] * p.work[0]
	for i := 1; i < n; i++ {
		re, im := p.work[2*i-1], p.work[2*i]
		p.power[i] = float32(re*re) + float32(im*im)
	}
	p.filter.bank.sum(p.power[:n], p.power[n:])
}

// synthesize adds the first half of the result to the second half of the previous result.
//
// Parameters:
//   - samples: receives the output.
func (p *Preprocessor) synthesize(samples []int16) {
	n := p.size
	for i := range samples {
		switch v := p.tail[i] + float32(p.work[i]*p.window[i]); {
		case v < -32767.5:
			samples[i] = -32768
		case v > 32766.5:
			samples[i] = 32767
		default:
			samples[i] = int16(math.Floor(.5 + float64(v)))
		}
		p.tail[i] = p.work[n+i] * p.window[n+i]
	}
}
