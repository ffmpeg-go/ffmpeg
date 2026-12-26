// noise source
// Copyright (c) 2015 Kyle Swanson <k@ylo.ph>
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

// Ported to Go from libavfilter/asrc_anoisesrc.c in FFmpeg 9.1.

package source

import (
	"math"
	"math/rand/v2"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/lfg"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "anoisesrc", Description: "Generate a noise audio signal.",
		Options: []string{"sample_rate", "amplitude", "duration", "color", "seed", "nb_samples", "density"},
		Aliases: map[string]string{
			"r": "sample_rate", "a": "amplitude", "d": "duration", "colour": "color", "c": "color", "s": "seed", "n": "nb_samples",
		},
		Outputs: avfilter.AudioPads, New: newNoise,
	})
}

// randomSeed reads an option for the seed of random numbers. If the user does not give a seed, the result is random.
//
// Parameters:
//   - o: the options.
//   - name: the name of the option.
func randomSeed(o *avutil.Options, name string) uint32 {
	if seed := o.Int(name, -1, -1, math.MaxUint32); seed >= 0 {
		return uint32(seed)
	}
	return rand.Uint32()
}

// noiseColor changes white noise to noise with a different spectrum.
type noiseColor interface {
	// next returns the next value for a value of white noise.
	next(white float64) float64
}

// noise is the source anoisesrc.
type noise struct {
	tone
	amplitude float64
	samples   int
	random    lfg.Generator
	color     noiseColor
}

// newNoise makes the source anoisesrc.
func newNoise(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	duration := o.Duration("duration", 0)
	if duration == 0 {
		duration = -1
	}
	n := &noise{
		tone:      newTone(c, o.Int("sample_rate", 48000, 15, math.MaxInt32), duration),
		amplitude: o.Float("amplitude", 1, 0, 1), samples: o.Int("nb_samples", 1024, 1, math.MaxInt32),
		random: lfg.New(randomSeed(o, "seed")),
	}
	density := o.Float("density", 0.05, 0, 1)
	names := map[string]int{"white": 0, "pink": 1, "brown": 2, "blue": 3, "violet": 4, "velvet": 5}
	n.color = [...]noiseColor{
		whiteNoise{}, &pinkNoise{sign: 1}, &brownNoise{sign: 1}, &pinkNoise{sign: -1}, &brownNoise{sign: -1},
		velvetNoise{n.amplitude * density, n.amplitude},
	}[o.NamedInt("color", 0, 0, len(names)-1, names)]
	return n, nil
}

// Negotiate implements [avfilter.Negotiator].
func (n *noise) Negotiate() error {
	n.context.SetCommon(avfilter.Formats{
		SampleFormats: avfilter.NewList(avutil.SampleDouble), Rates: avfilter.NewList(n.rate), Layouts: avfilter.NewList(avutil.DefaultLayout(1)),
	})
	return nil
}

// Activate implements [avfilter.Activator].
func (n *noise) Activate() error {
	out := n.context.Outputs[0]
	if !out.Wanted() {
		return avfilter.ErrNotReady
	}
	frame := n.next(n.samples)
	if frame == nil {
		return nil
	}
	values := avutil.View[float64](frame.Data[0])[:frame.Samples]
	for i := range values {
		values[i] = n.color.next(n.amplitude * (float64(2*(float64(n.random.Next())/math.MaxUint32)) - 1))
	}
	return out.Push(frame)
}

// whiteNoise keeps the noise.
type whiteNoise struct{}

// next implements [noiseColor].
func (whiteNoise) next(white float64) float64 { return white }

// pinkNoise is the sum of low-pass filters. With the sign -1, it makes blue noise.
//
// The coefficients are from http://www.musicdsp.org/files/pink.txt.
type pinkNoise struct {
	sign  float64 // The sign of the feedback.
	state [6]float64
	last  float64
}

// next implements [noiseColor].
func (p *pinkNoise) next(white float64) float64 {
	feedback := [...]float64{0.99886, 0.99332, 0.96900, 0.86650, 0.55000, -0.7616}
	gain := [...]float64{0.0555179, 0.0750759, 0.1538520, 0.3104856, 0.5329522, -0.0168980}
	sum := 0.
	for i := range p.state {
		p.state[i] = float64(p.sign*feedback[i]*p.state[i]) + float64(white*gain[i])
		sum += p.state[i]
	}
	sum = sum + p.last + float64(white*0.5362)
	p.last = white * 0.115926
	return sum * 0.11
}

// brownNoise is an integrator. With the sign -1, it makes violet noise.
type brownNoise struct{ sign, last float64 }

// next implements [noiseColor].
func (b *brownNoise) next(white float64) float64 {
	b.last = (float64(0.02*white) + float64(b.sign*b.last)) / 1.02
	return b.last * 3.5
}

// velvetNoise has pulses with the same size at random times.
type velvetNoise struct{ limit, amplitude float64 }

// next implements [noiseColor].
func (v velvetNoise) next(white float64) float64 {
	pulse := 0.
	if math.Abs(white) < v.limit {
		pulse = v.amplitude
	}
	return math.Copysign(pulse, white)
}
