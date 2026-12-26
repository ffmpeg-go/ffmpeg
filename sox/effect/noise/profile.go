// noiseprof - SoX Noise Profiling Effect.
//
// Written by Ian Turner (vectro@vectro.org)
// Copyright 1999 Ian Turner and others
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

// Ported to Go from src/noiseprof.c and src/noisered.h in sox_ng 14.9.0.1.

// Package noise has the effects that measure noise and remove it.
package noise

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"os"

	"github.com/avsuite-go/ffmpeg/sox/effect"
	"github.com/avsuite-go/ffmpeg/sox/internal/dsp"
)

func init() {
	effect.Register(&effect.Descriptor{Name: "noiseprof", Usage: "[profile-file(-)]", New: newProfile})
}

const (
	windowSize  = 2048             // The number of samples in a block.
	frequencies = windowSize/2 + 1 // The number of frequencies in a profile.
)

// profile is the effect "noiseprof".
type profile struct {
	name     string // The name of the file for the result, or "-" for the report of the chain.
	output   io.Writer
	file     *os.File
	channels []*profiler
}

// newProfile makes the effect "noiseprof".
func newProfile(args []string) (effect.Effect, error) {
	switch len(args) {
	case 0:
		return &profile{name: "-"}, nil
	case 1:
		return &profile{name: args[0]}, nil
	}
	return nil, effect.ErrUsage
}

// Start implements [effect.Effect].
func (p *profile) Start(c *effect.Context) ([]effect.Processor, error) {
	c.Out.Precision = c.In.Precision
	if p.output = c.Report; p.name != "-" {
		var err error
		if p.file, err = os.Create(p.name); err != nil {
			return nil, err
		}
		p.output = p.file
	}
	return effect.PerChannel(c, func(int) effect.Processor {
		channel := &profiler{owner: p, block: make([]float64, windowSize)}
		p.channels = append(p.channels, channel)
		return channel
	}), nil
}

// profiler measures the noise in one channel.
type profiler struct {
	owner *profile
	block []float64
	place int // The number of samples in the block.

	sums   [frequencies]float32 // The sum of the logarithms of the power for each frequency.
	counts [frequencies]int     // The number of values in each sum.
}

// Flow implements [effect.Processor].
func (p *profiler) Flow(in, out []int32) (int, int, error) {
	n := copy(out, in)
	var clips int64 // SoX does not count these samples.
	for _, v := range in[:n] {
		p.block[p.place] = float64(effect.ToFloat32(v, &clips))
		if p.place++; p.place == windowSize {
			p.collect()
			p.place = 0
		}
	}
	return n, n, nil
}

// collect adds the spectrum of the block to the sums.
func (p *profiler) collect() {
	for i, power := range dsp.PowerSpectrum(p.block) {
		if v := float32(power); v > 0 {
			p.sums[i] += float32(math.Log(float64(v)))
			p.counts[i]++
		}
	}
}

// Stop implements [effect.Stopper]. The first channel writes the profile for all channels.
func (p *profiler) Stop() error {
	if p.place > 0 {
		clear(p.block[min(p.place+1, windowSize):]) // SoX does not clear the first old sample.
		p.collect()
	}
	if channels := p.owner.channels; channels[len(channels)-1] == p {
		return p.owner.write()
	}
	return nil
}

// write writes the profile and closes the file.
func (p *profile) write() error {
	var b bytes.Buffer
	for n, channel := range p.channels {
		fmt.Fprintf(&b, "Channel %d: ", n)
		for i, sum := range channel.sums {
			if i > 0 {
				b.WriteString(", ")
			}
			fmt.Fprintf(&b, "%f", sum/float32(max(channel.counts[i], 1)))
		}
		b.WriteByte('\n')
	}
	_, err := b.WriteTo(p.output)
	if p.file != nil {
		if closed := p.file.Close(); err == nil {
			err = closed
		}
	}
	return err
}
