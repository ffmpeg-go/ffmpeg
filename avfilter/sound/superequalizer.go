// the filter superequalizer, an equalizer with 18 bands
// Copyright (c) 2002 Naoki Shibata
// Copyright (c) 2017 Paul B Mahol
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

// Ported to Go from libavfilter/af_superequalizer.c in FFmpeg 9.1.

package sound

import (
	"math"
	"strconv"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// superBands has the frequencies between the bands of the filter superequalizer.
var superBands = [17]float32{
	65.406392, 92.498606, 130.81278, 184.99721, 261.62557, 369.99442, 523.25113, 739.9884, 1046.5023,
	1479.9768, 2093.0045, 2959.9536, 4186.0091, 5919.9072, 8372.0181, 11839.814, 16744.036,
}

const (
	superSize  = 1 << 14         // The number of samples in a transform.
	superBlock = superSize/2 - 1 // The number of samples in a frame, and the length of the impulse response.
)

func init() {
	var options []string
	for i := range len(superBands) + 1 {
		options = append(options, strconv.Itoa(i+1)+"b")
	}
	registerEffects(effectKind{
		name: "superequalizer", description: "Apply 18 band equalization filter.", options: options, formats: realFormats[:1], wrap: withBlocks,
		make: func(o *avutil.Options) (processor, error) {
			e := &superEqualizer{}
			for i, name := range options {
				e.gains[i] = single(o, name, 1, 0, 20)
			}
			return e, nil
		},
	})
}

// superEqualizer changes the gain of 18 frequency bands with one long impulse response.
type superEqualizer struct {
	gains            [len(superBands) + 1]float32
	forward, inverse *tx.Transform[float32]
	response         []float32   // The transform of the impulse response.
	rest             [][]float32 // For each channel, the result that belongs to the next frame.
	samples          []float32
	spectrum         []float32
}

// configure implements [processor].
func (e *superEqualizer) configure(in *avfilter.Link) (err error) {
	if e.forward, err = tx.New[float32](tx.RDFT, superSize, false, 1, 0); err != nil {
		return err
	}
	if e.inverse, err = tx.New[float32](tx.RDFT, superSize, true, 1, 0); err != nil {
		return err
	}
	e.response, e.spectrum, e.samples = make([]float32, superSize+2), make([]float32, superSize+2), make([]float32, superSize+2)
	e.rest = make([][]float32, in.Layout.Channels)
	for i := range e.rest {
		e.rest[i] = make([]float32, superBlock)
	}
	attenuation := float32(96) // The attenuation of the window in dB.
	beta := .1102 * (attenuation - 8.7)
	scale := superBessel(beta)
	for i := range superBlock {
		n := i - superBlock/2
		x := float32(n)
		window := superBessel(beta*superRoot(1-4*x*x/((superBlock-1)*(superBlock-1)))) / scale
		e.samples[i] = e.impulse(n, float32(in.SampleRate)) * window
	}
	e.forward.Real(e.response, e.samples, 1)
	return nil
}

// superBessel returns the modified Bessel function of the first kind with the order 0. It has the same errors as the function of
// FFmpeg.
//
// Parameters:
//   - x: the parameter.
func superBessel(x float32) float32 {
	var sum, factorial float32 = 1, 1
	for i := 1; i <= 15; i++ {
		factorial *= float32(i)
		t := float32(libm.Pow(float64(x/2), float64(i)) / float64(factorial))
		sum += float32(t * t)
	}
	return sum
}

// superRoot returns the square root.
//
// Parameters:
//   - x: the parameter.
func superRoot(x float32) float32 { return float32(math.Sqrt(float64(x))) }

// impulse returns a value of the impulse response without the window.
//
// Parameters:
//   - n: the time. The value 0 is the center.
//   - rate: the sample rate.
func (e *superEqualizer) impulse(n int, rate float32) float32 {
	lowPass := func(frequency float32) float32 {
		time := 1 / rate
		omega := float32(2 * math.Pi * float64(frequency))
		if angle := float32(n) * omega * time; angle != 0 {
			return 2 * frequency * time * libm.Sin32(angle) / angle
		}
		return 2 * frequency * time
	}
	last := lowPass(superBands[0])
	sum, i := e.gains[0]*last, 1
	for ; i < len(superBands) && superBands[i] < rate/2; i++ {
		next := lowPass(superBands[i])
		sum += float32(e.gains[i] * (next - last))
		last = next
	}
	var one float32
	if n == 0 {
		one = 1
	}
	return sum + float32(e.gains[i]*(one-last))
}

// block returns the number of samples in a frame.
func (e *superEqualizer) block() int { return superBlock }

// process implements [processor].
func (e *superEqualizer) process(frame *avutil.Frame, _ bool) {
	eachChannel(frame, func(c int, samples []float32, _ int) {
		clear(e.samples[copy(e.samples, samples):])
		e.forward.Real(e.spectrum, e.samples, 1)
		response := tx.ToComplex(e.response)
		for i, v := range tx.ToComplex(e.spectrum) {
			r := response[i]
			e.spectrum[2*i] = float32(r.Re*v.Re) - float32(r.Im*v.Im)
			e.spectrum[2*i+1] = float32(r.Im*v.Re) + float32(r.Re*v.Im)
		}
		e.inverse.Real(e.samples, e.spectrum, 1)
		// The sum of the rest of the frame before and the start of the result is the output. As in FFmpeg, a short frame does not change
		// the position of the rest.
		rest := e.rest[c]
		for i := range rest {
			rest[i] += float32(e.samples[i] / superSize)
		}
		copy(samples, rest)
		for i := range rest {
			rest[i] = e.samples[superBlock+i] / superSize
		}
	})
}
