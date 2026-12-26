// LAME, fast Hartley transform
// Copyright (c) 1988, 1993 Ron Mayer
// Copyright (c) 1999-2000 Takehiro Tominaga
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

// Ported to Go from libmp3lame/fft.c in LAME 3.100.

package lame

import (
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	longTransform  = 1024 // The number of samples in a long transform of the psychoacoustic model.
	shortTransform = 256  // The same for a short transform.
)

// hartley calculates a discrete Hartley transform. The program can calculate the energies from the result.
type hartley struct {
	window []float32
	order  []uint16 // The position of the first sample for each group of four outputs in the first half.
}

// longHartley is the transform for long blocks. It has a Blackman window.
var longHartley = newHartley(longTransform, func(i int) float64 {
	x := float64(math.Pi * (float64(i) + .5))
	return 0.42 - float64(0.5*libm.Cos(2*x/longTransform)) + float64(0.08*libm.Cos(4*x/longTransform))
})

// shortHartley is the transform for short blocks. It has a Hann window.
var shortHartley = newHartley(shortTransform, func(i int) float64 {
	i = min(i, shortTransform-1-i)
	return 0.5 * (1 - libm.Cos(2*math.Pi*(float64(i)+0.5)/shortTransform))
})

// newHartley makes the tables of a transform.
//
// Parameters:
//   - size: the number of samples, which is a power of two.
//   - window: this function returns the window for each sample.
func newHartley(size int, window func(i int) float64) *hartley {
	h := &hartley{make([]float32, size), make([]uint16, size/8)}
	for i := range h.window {
		h.window[i] = float32(window(i))
	}
	for i := range h.order {
		h.order[i] = bits.Reverse16(uint16(i)) >> (16 - bits.Len(uint(size/8)))
	}
	return h
}

// transform calculates the transform. It is fft_long and fft_short in LAME.
//
// Parameters:
//   - out: the function writes the results here.
//   - samples: the samples.
func (h *hartley) transform(out, samples []float32) {
	n := len(h.window)
	out, samples = out[:n], samples[:n]
	for i, start := range h.order {
		for half := range 2 {
			at := int(start) + half
			product := func(offset int) float32 { return float32(samples[at+offset] * h.window[at+offset]) }
			f0, f1, f2, f3 := product(0), product(n/2), product(n/4), product(3*n/4)
			f0, f1 = f0+f1, f0-f1
			f2, f3 = f2+f3, f2-f3
			group := out[half*n/2+4*i:][:4]
			group[0], group[1], group[2], group[3] = f0+f2, f1+f3, f0-f2, f1-f3
		}
	}
	butterflies.Best(out)
}

// firstTurns contains the cosine and the sine of the first angle for each step of [butterflies].
var firstTurns = [4][2]float32{
	{9.238795325112867e-01, 3.826834323650898e-01},
	{9.951847266721969e-01, 9.801714032956060e-02},
	{9.996988186962042e-01, 2.454122852291229e-02},
	{9.999811752826011e-01, 6.135884649154475e-03},
}

// turn contains the cosines and sines for one column of a step of [butterflies].
type turn struct {
	c1, s1 float32
	c2, s2 float32 // These are for the double angle.
}

// turnTables contains the turns of each step. The number of turns is one half of the distance in the first step minus 1.
var turnTables = func() (tables [4][]turn) {
	for i, first := range firstTurns {
		c, s := first[0], first[1]
		for range 2<<(2*i) - 1 {
			tables[i] = append(tables[i], turn{c, s, 1 - float32(2*s*s), 2 * s * c})
			c, s = float32(c*first[0])-float32(s*first[1]), float32(c*first[1])+float32(s*first[0])
		}
	}
	return tables
}()

// butterflies calculates the steps of a Hartley transform after the first one. It is fht in LAME.
//
// Parameters:
//   - z: the numbers.
var butterflies = kernel.New(butterfliesPlain)

// butterfliesPlain is the plain version of [butterflies].
//
// Parameters: refer to butterflies.
func butterfliesPlain(z []float32) {
	for step, distance := 0, 4; distance < len(z); step, distance = step+1, 4*distance {
		for start := 0; start < len(z); start += 4 * distance {
			butterflyGroup(z[start:][:4*distance], turnTables[step])
		}
	}
}

// butterflyGroup calculates one group of a step.
//
// Parameters:
//   - z: the numbers. Each quarter is the result of a smaller transform.
//   - turns: the turns of the step.
func butterflyGroup(z []float32, turns []turn) {
	k := len(z) / 4
	a, b, c, d := z[:k], z[k:][:k], z[2*k:][:k], z[3*k:][:k]
	f0, f1, f2, f3 := a[0]+b[0], a[0]-b[0], c[0]+d[0], c[0]-d[0]
	a[0], b[0], c[0], d[0] = f0+f2, f1+f3, f0-f2, f1-f3
	h := k / 2
	f0, f1 = a[h]+b[h], a[h]-b[h]
	f2, f3 = float32(float64(c[h])*math.Sqrt2), float32(float64(d[h])*math.Sqrt2)
	a[h], b[h], c[h], d[h] = f0+f2, f1+f3, f0-f2, f1-f3
	for n, t := range turns {
		i := n + 1
		j := k - i
		v, u := float32(t.s2*b[i])-float32(t.c2*b[j]), float32(t.c2*b[i])+float32(t.s2*b[j])
		f0, f1, g0, g1 := a[i]+u, a[i]-u, a[j]+v, a[j]-v
		v, u = float32(t.s2*d[i])-float32(t.c2*d[j]), float32(t.c2*d[i])+float32(t.s2*d[j])
		f2, f3, g2, g3 := c[i]+u, c[i]-u, c[j]+v, c[j]-v
		v, u = float32(t.s1*f2)-float32(t.c1*g3), float32(t.c1*f2)+float32(t.s1*g3)
		c[i], a[i], d[j], b[j] = f0-u, f0+u, g1-v, g1+v
		v, u = float32(t.c1*g2)-float32(t.s1*f3), float32(t.s1*g2)+float32(t.c1*f3)
		c[j], a[j], d[i], b[i] = g0-u, g0+u, f1-v, f1+v
	}
}

// energies calculates the energy of each frequency from a Hartley transform.
//
// Parameters:
//   - out: the function writes the energies here. It has one element more than one half of the transform.
//   - z: the transform.
func energies(out, z []float32) {
	n := len(z)
	out[0] = z[0] * z[0]
	out = out[:n/2+1]
	for i := 1; i < len(out); i++ {
		re, im := z[i], z[n-i]
		out[i] = (float32(re*re) + float32(im*im)) * 0.5
	}
}
