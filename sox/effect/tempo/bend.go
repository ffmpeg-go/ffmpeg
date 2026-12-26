// libSoX effect: Pitch Bend   (c) 2008 robs@users.sourceforge.net
//
// Portions based on http://www.dspdimension.com/download smbPitchShift.cpp:
//
// COPYRIGHT 1999-2006 Stephan M. Bernsee <smb [AT] dspdimension [DOT] com>
//
//             The Wide Open License (WOL)
//
// Permission to use, copy, modify, distribute and sell this software and its
// documentation for any purpose is hereby granted without fee, provided that
// the above copyright notice and this license appear in all source copies.
// THIS SOFTWARE IS PROVIDED "AS IS" WITHOUT EXPRESS OR IMPLIED WARRANTY OF
// ANY KIND. See http://www.dspguru.com/wol.htm for more information.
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

// Ported to Go from src/bend.c in sox_ng 14.9.0.1.

package tempo

import (
	"fmt"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/sox/effect"
	"github.com/avsuite-go/ffmpeg/sox/internal/dsp"
)

func init() {
	effect.Register(&effect.Descriptor{Name: "bend", Usage: "[-f frame-rate] [-o over-sample] {start(+),cents,end(+)}", New: newBend})
}

// bend is the effect "bend". It changes the pitch slowly from one position to a different one.
type bend struct {
	frameRate int // The number of blocks for each second.
	overlap   int // The number of blocks that contain each sample.
	steps     []bendStep
}

// bendStep is one change of the pitch.
type bendStep struct {
	from, to effect.Position
	octaves  float32

	start, length int64 // The number of samples.
}

// newBend makes the effect "bend".
func newBend(args []string) (effect.Effect, error) {
	a := effect.Arguments{List: args}
	b := &bend{frameRate: 25, overlap: 16}
	for {
		option, value := a.Option("f:o:")
		if option == 0 {
			break
		}
		if option == 'f' {
			b.frameRate = int(a.Limited("frame rate", value, 10, 80))
		} else {
			b.overlap = int(a.Limited("overlap", value, 4, 32))
		}
	}
	if err := a.Err(); err != nil {
		return nil, err
	}
	for _, text := range a.List {
		step, err := parseStep(text)
		if err != nil {
			return nil, err
		}
		b.steps = append(b.steps, step)
	}
	return b, nil
}

// parseStep reads a change of the pitch.
//
// Parameters:
//   - text: the start, the number of cents, and the end.
func parseStep(text string) (bendStep, error) {
	var step bendStep
	bad := fmt.Errorf("the bend %q does not have the form start,cents,end", text)
	fields := strings.Split(text, ",")
	if len(fields) != 3 {
		return step, bad
	}
	cents, err := effect.ParseNumber("shift", fields[1])
	if err != nil {
		return step, err
	}
	step.octaves = float32(cents) / 1200
	positions, err := effect.ParsePositions([]string{fields[0], fields[2]}, '+')
	if err != nil {
		return step, bad
	}
	step.from, step.to = positions[0], positions[1]
	return step, nil
}

// resolve calculates the positions. It returns false if no step has a length.
//
// Parameters:
//   - signal: the input signal.
func (b *bend) resolve(signal *effect.Signal) (bool, error) {
	var latest int64
	changes := false
	for i := range b.steps {
		step := &b.steps[i]
		var err error
		if step.start, err = step.from.Resolve(signal, latest); err != nil {
			return false, err
		}
		end, err := step.to.Resolve(signal, step.start)
		if err != nil {
			return false, err
		}
		if end < step.start || i > 0 && step.start < b.steps[i-1].start {
			return false, fmt.Errorf("the bend %d starts before the bend before it, or ends before its start", i+1)
		}
		step.length = end - step.start
		latest = end
		changes = changes || step.length > 0
	}
	return changes, nil
}

// Start implements [effect.Effect].
func (b *bend) Start(c *effect.Context) ([]effect.Processor, error) {
	if changes, err := b.resolve(&c.In); err != nil || !changes {
		return nil, err
	}
	size := 2
	for n := int(c.In.Rate/float64(b.frameRate) + .5); n > 2; n /= 2 {
		size *= 2
	}
	if size < b.overlap {
		return nil, fmt.Errorf("the sample rate is too low for an overlap of %d", b.overlap)
	}
	if size > 1<<24 {
		return nil, fmt.Errorf("a sample rate of %g Hz is too high", c.In.Rate)
	}
	window := make([]float32, size)
	for i := range window {
		window[i] = float32(-.5*libm.Cos32(float32(2*math.Pi*float64(i)/float64(size)))) + .5
	}
	return effect.PerChannel(c, func(int) effect.Processor {
		return &bender{
			context: c, steps: b.steps, size: size, overlap: b.overlap, window: window, shift: 1,
			fft: dsp.NewFFT(2 * size), work: make([]float64, 2*size), place: size - size/b.overlap,
			in: make([]float32, size), out: make([]float32, size+size/b.overlap),
			lastPhase: make([]float32, size/2+1), sumPhase: make([]float32, size/2+1),
			found: make([]partial, size/2+1), moved: make([]partial, size/2+1),
		}
	}), nil
}

// partial is one frequency of a block.
type partial struct{ level, frequency float32 }

// bender changes the pitch of one channel. It measures the frequencies of a block from the change of the phase since the
// last block, and makes a new block with different frequencies.
type bender struct {
	context *effect.Context
	steps   []bendStep // The changes that are not complete.
	size    int        // The length of a block.
	overlap int
	window  []float32
	shift   float32 // The factor for the pitch after the complete steps.
	done    int64   // The number of samples that are complete.

	fft     *dsp.FFT
	work    []float64
	in      []float32
	place   int       // The number of samples in the input block.
	out     []float32 // The sum of the last output blocks.
	pending []float32 // The output samples that are complete.

	lastPhase, sumPhase []float32
	found, moved        []partial
}

// Flow implements [effect.Processor].
func (b *bender) Flow(in, out []int32) (int, int, error) {
	n := min(len(in), len(out))
	for i, v := range in[:n] {
		b.in[b.place] = effect.ToFloat32(v, &b.context.Clips)
		var sample float32
		if b.pending != nil {
			sample = b.pending[b.place-(b.size-len(b.pending))]
		}
		out[i] = effect.FromFloat32(sample, &b.context.Clips)
		b.done++
		if b.place++; b.place == b.size {
			b.block()
		}
	}
	return n, n, nil
}

// Stop implements [effect.Stopper].
func (b *bender) Stop() error {
	if len(b.steps) > 0 {
		b.context.Warn("the sound ends before the end of %d bends", len(b.steps))
	}
	return nil
}

// currentShift returns the factor for the pitch at this position.
func (b *bender) currentShift() float32 {
	if len(b.steps) > 0 && b.done >= b.steps[0].start+b.steps[0].length {
		b.shift *= libm.Pow32(2, b.steps[0].octaves)
		b.steps = b.steps[1:]
	}
	if len(b.steps) > 0 && b.done >= b.steps[0].start {
		s := &b.steps[0]
		progress := float32(b.done-s.start) / float32(s.length)
		return b.shift * libm.Pow32(2, float32(progress*s.octaves))
	}
	return b.shift
}

// block changes the pitch of the samples in the input block.
func (b *bender) block() {
	shift := b.currentShift()
	step := b.size / b.overlap
	width := float32(b.context.In.Rate / float64(b.size)) // The distance of two frequencies.
	expected := float32(float32(2*math.Pi)*float32(step)) / float32(b.size)

	for i, v := range b.in {
		b.work[2*i], b.work[2*i+1] = float64(float32(v*b.window[i])), 0
	}
	b.fft.Complex(b.work)
	for k := range b.found {
		re, im := float32(b.work[2*k]), float32(-b.work[2*k+1])
		phase := libm.Atan232(im, re)
		change := phase - b.lastPhase[k]
		b.lastPhase[k] = phase
		change -= float32(float32(k) * expected)
		// Remove the complete turns.
		half := int64(change / math.Pi)
		if half >= 0 {
			half += half & 1
		} else {
			half -= half & 1
		}
		change -= float32(math.Pi * float32(half))
		change = float32(float32(b.overlap)*change) / (2 * math.Pi)
		b.found[k] = partial{
			level:     2 * float32(math.Sqrt(float64(float32(re*re)+float32(im*im)))),
			frequency: (float32(k) + change) * width,
		}
	}

	clear(b.moved)
	for k, p := range b.found {
		if to := float32(k) * shift; to < float32(len(b.moved)) {
			m := &b.moved[int(to)]
			m.level += p.level
			m.frequency = p.frequency * shift
		}
	}

	for k, p := range b.moved {
		change := p.frequency - float32(float32(k)*width)
		change /= width
		change = float32(float32(2*float32(math.Pi))*change) / float32(b.overlap)
		b.sumPhase[k] += change + float32(float32(k)*expected)
		phase := b.sumPhase[k]
		b.work[2*k] = float64(p.level * libm.Cos32(phase))
		b.work[2*k+1] = float64(-p.level * libm.Sin32(phase))
	}
	clear(b.work[b.size+2:])
	b.fft.InverseComplex(b.work)

	// Remove the output of the last block, and add the new one.
	copy(b.out, b.out[step:])
	clear(b.out[b.size:])
	scale := float32(b.size / 2 * b.overlap)
	for i, w := range b.window {
		b.out[i] += float32(float32(2*w)*float32(b.work[2*i])) / scale
	}
	b.pending = b.out[:step]
	copy(b.in, b.in[step:])
	b.place = b.size - step
}
