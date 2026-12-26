// Center Cut 1.4.0
// Copyright (C) 2006-2007  Moitah (moitah@yahoo.com)
//
// Translated from C# to C and adapted to SoX
// by Martin Guy <martinwguy@gmail.com>
//
// This program is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from src/centercut.c in sox_ng 14.9.0.1.

package channel

import (
	"errors"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/sox/effect"
	"github.com/avsuite-go/ffmpeg/sox/internal/dsp"
)

func init() {
	effect.Register(&effect.Descriptor{Name: "centercut", Usage: "[-a gain] [-b] [-w size]", Gain: true, New: newCenterCut})
}

// centerCut is the effect "centercut". It moves the sound that is in the two channels to a third channel.
type centerCut struct {
	gain float64
	bass bool // Keep the low frequencies in the first two channels.
	size int  // The length of the window.
}

// newCenterCut makes the effect "centercut".
func newCenterCut(args []string) (effect.Effect, error) {
	a := effect.Arguments{List: args}
	e := &centerCut{gain: 1, size: 8192}
	for {
		option, value := a.Option("a:bw:")
		switch option {
		case 0:
			if e.size&(e.size-1) != 0 && a.Err() == nil {
				return nil, errors.New("the size of the window must be a power of 2")
			}
			return e, a.Finish()
		case 'a':
			e.gain = a.Limited("gain", value, -math.MaxFloat64, math.MaxFloat64)
		case 'b':
			e.bass = true
		case 'w':
			e.size = int(a.Limited("size", value, 8, 32768))
		}
	}
}

// Start implements [effect.Effect].
func (e *centerCut) Start(c *effect.Context) ([]effect.Processor, error) {
	if c.In.Channels != 2 {
		return nil, errors.New("the input must have two channels")
	}
	c.Out.Channels = 3
	p := &centerCutter{
		context: c, gain: e.gain, hop: e.size / windows, before: make([]float64, e.size), after: raisedCosine(e.size),
		order: make([]int32, e.size), hartley: newHartley(e.size),
		left: make([]float64, e.size), right: make([]float64, e.size), center: make([]float64, e.size),
		sum: make([]float64, e.size),
	}
	if e.bass {
		p.lowest = int(200 / (math.RoundToEven(c.In.Rate) / float64(e.size)))
	}
	shift := 32 - bits.TrailingZeros(uint(e.size))
	scale := 1 / float64(e.size) * (2. / windows) * .5 * levelScale
	for i := range p.order {
		p.order[i] = int32(bits.Reverse32(uint32(i)) >> shift)
		p.before[i] = p.after[p.order[i]] * scale
	}
	for i, v := range p.after {
		p.after[i] = v * v * (.5 / (5. / 16))
	}
	p.in.Zeros(2 * (e.size - p.hop))
	return effect.Together(p), nil
}

// windows is the number of windows that contain each sample.
const windows = 4

// levelScale is the level of the center during the calculations.
const levelScale = 32768

// raisedCosine makes a window.
//
// Parameters:
//   - n: the length.
func raisedCosine(n int) []float64 {
	w := make([]float64, n)
	for i := range w {
		w[i] = .5 * (1 - libm.Cos(2*math.Pi/float64(n)*(float64(i)+.5)))
	}
	return w
}

// centerCutter does the work of the effect. It compares the spectrums of the channels.
type centerCutter struct {
	context       *effect.Context
	gain          float64
	lowest        int // The first frequency that can be in the center.
	hop           int // The distance between two windows.
	before, after []float64
	order         []int32 // The positions in the order of the bit reversal.
	hartley       hartley

	in, out             dsp.FIFO[float64]
	left, right, center []float64 // The spectrums.
	sum                 []float64 // The sum of the last windows of the center.
	blocks              int       // The number of windows that are complete.
	missing             int64     // The number of input frames minus the number of output frames.
	drained             bool
}

// process does all windows that are possible with the input until now.
func (p *centerCutter) process() {
	size := len(p.order)
	for p.in.Len() >= 2*size {
		in := p.in.Peek()[:2*size]
		p.findCenter(in)
		for i, v := range p.center {
			p.sum[i] += float64(v * p.after[i])
		}
		// The first windows have only a part of the samples of the sound.
		if p.blocks++; p.blocks >= windows {
			out := p.out.Extend(3 * p.hop)
			for i, v := range p.sum[:p.hop] {
				c := v * (1. / levelScale)
				l, r := in[2*i]-float64(c), in[2*i+1]-float64(c)
				out[3*i], out[3*i+1], out[3*i+2] = l*p.gain, r*p.gain, float64(c)*p.gain
			}
		}
		copy(p.sum, p.sum[p.hop:])
		clear(p.sum[size-p.hop:])
		p.in.Next(2 * p.hop)
	}
}

// findCenter calculates the sound that the channels have in common, without the window.
//
// Parameters:
//   - in: the samples of the two channels.
func (p *centerCutter) findCenter(in []float64) {
	size := len(p.order)
	for i, j := range p.order {
		p.left[i], p.right[i] = in[2*j]*p.before[i], in[2*j+1]*p.before[i]
	}
	p.hartley.transform(p.left)
	p.hartley.transform(p.right)
	p.center[0], p.center[1] = 0, 0
	for i := 1; i < size/2; i++ {
		lr, li := p.left[i]+p.left[size-i], p.left[i]-p.left[size-i]
		rr, ri := p.right[i]+p.right[size-i], p.right[i]-p.right[size-i]
		sumR, sumI, diffR, diffI := lr+rr, li+ri, lr-rr, li-ri
		sum := float64(sumR*sumR) + float64(sumI*sumI)
		difference := float64(diffR*diffR) + float64(diffI*diffI)
		level := 0.
		if sum > 1e-15 && i >= p.lowest {
			level = .5 - float64(math.Sqrt(difference/sum)*.5)
		}
		re, im := float64(sumR*level), float64(sumI*level)
		p.center[p.order[i]] = re + im
		p.center[p.order[size-i]] = re - im
	}
	p.hartley.transform(p.center)
}

// store writes the samples that are complete and returns their number.
//
// Parameters:
//   - out: the destination.
func (p *centerCutter) store(out []int32) int {
	n := min(len(out)/3*3, p.out.Len())
	for i, v := range p.out.Next(n) {
		out[i] = effect.Round(v, &p.context.Clips)
	}
	p.missing -= int64(n / 3)
	return n
}

// Flow implements [effect.Processor].
func (p *centerCutter) Flow(in, out []int32) (int, int, error) {
	n := p.store(out)
	if p.out.Len() > 0 {
		return 0, n, nil
	}
	effect.Load(p.in.Extend(len(in)), in)
	p.missing += int64(len(in) / 2)
	p.process()
	return len(in), n, nil
}

// Drain implements [effect.Drainer].
func (p *centerCutter) Drain(out []int32) (int, error) {
	if !p.drained {
		p.drained = true
		for int64(p.out.Len()/3) < p.missing {
			p.in.Zeros(2 * p.hop)
			p.process()
		}
		p.out.Trim(p.out.Len() - int(p.missing)*3)
	}
	return p.store(out), nil
}

// hartley calculates the Hartley transform of blocks with one length. The table has one period of a sine.
type hartley []float64

// newHartley makes the table.
//
// Parameters:
//   - n: the length of the blocks, a power of 2.
func newHartley(n int) hartley {
	h := make(hartley, n)
	for i := range h {
		h[i] = libm.Sin(2 * math.Pi / float64(n) * float64(i))
	}
	return h
}

// transform replaces a block by its transform. The input must be in the order of the bit reversal.
//
// Parameters:
//   - a: the block.
func (h hartley) transform(a []float64) {
	for start := 0; start < len(a); start += 8 {
		b := a[start:][:8]
		for i := 0; i < 8; i += 4 {
			s0, d0, s1, d1 := b[i]+b[i+1], b[i]-b[i+1], b[i+2]+b[i+3], b[i+2]-b[i+3]
			b[i], b[i+1], b[i+2], b[i+3] = s0+s1, d0+d1, s0-s1, d0-d1
		}
		sum, difference := float64(math.Sqrt2/2*(b[5]+b[7])), float64(math.Sqrt2/2*(b[5]-b[7]))
		b[0], b[4] = b[0]+b[4], b[0]-b[4]
		b[2], b[6] = b[2]+b[6], b[2]-b[6]
		b[1], b[5] = b[1]+sum, b[1]-sum
		b[3], b[7] = b[3]+difference, b[3]-difference
	}
	for n := 16; n <= len(a); n *= 2 {
		for start := 0; start < len(a); start += n {
			h.join(a[start:][:n])
		}
	}
}

// join makes one transform from two transforms that have the half of the length.
//
// Parameters:
//   - a: the transforms.
func (h hartley) join(a []float64) {
	half, quarter := len(a)/2, len(a)/4
	low, high := a[:half], a[half:]
	low[0], high[0] = low[0]+high[0], low[0]-high[0]
	low[quarter], high[quarter] = low[quarter]+high[quarter], low[quarter]-high[quarter]
	step := len(h) / len(a)
	cosines := h[len(h)/4:]
	for i := 1; i < quarter; i++ {
		j := half - i
		sin, cos := h[i*step], cosines[i*step]
		x := float64(high[i]*cos) + float64(high[j]*sin)
		y := float64(high[i]*sin) - float64(high[j]*cos)
		low[i], high[i], low[j], high[j] = low[i]+x, low[i]-x, low[j]+y, low[j]-y
	}
}
