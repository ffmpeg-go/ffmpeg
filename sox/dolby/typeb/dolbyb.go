// libSoX effect: dolbyb
// Copyright 1999-2008 Chris Bagwell And SoX Contributors
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License version 2
// as published by the Free Software Foundation.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from src/dolbyb.c in sox_ng 14.9.0.1.

// Package typeb has the effect "dolbyb", which adds or removes the noise reduction of the type Dolby B.
//
// It simulates the parts of an electronic circuit. The calculations use integers, thus the results are the same on all
// processors.
package typeb

import (
	"math"

	"github.com/avsuite-go/ffmpeg/sox/effect"
)

func init() {
	effect.Register(&effect.Descriptor{
		Name: "dolbyb", Usage: "[-e|-d] [-u factor] [-h] [-t threshold] [-a accuracy] [-f 1|2|3|4]", New: newDolbyB,
	})
}

// dolbyB is the effect "dolbyb".
type dolbyB struct {
	encode    bool
	all       bool
	factor    int
	form      int
	threshold float64 // The adjustment of the level at which the filter starts to slide, in dB.
	accuracy  float64 // The accuracy of the decoder in dB.
}

// newDolbyB makes the effect "dolbyb".
func newDolbyB(args []string) (effect.Effect, error) {
	e := &dolbyB{form: 4, accuracy: -5}
	a := effect.Arguments{List: args}
	for {
		switch letter, value := a.Option("dehu:t:a:f:"); letter {
		case 'd':
			e.encode = false
		case 'e':
			e.encode = true
		case 'h':
			e.all = true
		case 'u':
			e.factor = int(a.Limited("factor for the rate", value, 0, 100))
		case 't':
			e.threshold = a.Limited("threshold", value, -100, 100)
		case 'a':
			e.accuracy = a.Limited("accuracy", value, -100, 0)
		case 'f':
			e.form = int(a.Limited("order of the filters", value, 1, 4))
		case 0:
			return e, a.Finish()
		}
	}
}

// Start implements [effect.Effect].
func (e *dolbyB) Start(c *effect.Context) ([]effect.Processor, error) {
	s := settings{form: e.form, rate: int(c.In.Rate), factor: e.factor, all: e.all}
	if s.factor == 0 { // The sliding filter needs a rate of 200 kHz or more.
		s.factor = max((200000+s.rate-1)/s.rate, 1)
	}
	circuit := newCircuit(s.form, s.rate, s.factor, s.all)
	levels, threshold := s.levels(circuit), decibels(e.threshold)
	repeat := 1
	if e.all {
		repeat = s.factor
	}
	return effect.PerChannel(c, func(int) effect.Processor {
		p := newPath(circuit, levels, threshold)
		if e.encode {
			return process((&encoder{p}).next, repeat)
		}
		return process(newDecoder(p, decibels(e.accuracy)).next, repeat)
	}), nil
}

// decibels returns the factor for a level in dB.
//
// Parameters:
//   - level: the level.
func decibels(level float64) float64 { return math.Pow(10, level/20) }

// process returns a processor for one channel. The samples have only 16 bits, as in the C version.
//
// Parameters:
//   - next: processes one sample.
//   - repeat: the number of times that each sample is processed. The result is the mean.
func process(next func(int64) int64, repeat int) effect.Map {
	return func(in, out []int32) {
		for i, sample := range in {
			v, sum := int64(sample>>16)*sampleUnit, int64(0)
			for range repeat {
				sum += next(v)
			}
			v = sum / int64(repeat) / sampleUnit
			out[i] = int32(min(max(v, math.MinInt16), math.MaxInt16)) << 16
		}
	}
}
