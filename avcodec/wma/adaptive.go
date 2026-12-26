// Windows Media Audio Lossless decoder
// Copyright (c) 2007 Baptiste Coudurier, Benjamin Larsson, Ulion
// Copyright (c) 2008 - 2011 Sascha Sommer, Benjamin Larsson
// Copyright (c) 2011 Andreas Öman
// Copyright (c) 2011 - 2012 Mashiat Sarker Shakkhar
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

// Ported to Go from libavcodec/wmalosslessdec.c in FFmpeg 9.1.

package wma

import (
	"math/bits"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// sign returns 1 for a positive number, -1 for a negative number, and 0 for zero.
//
// Parameters:
//   - v: the number.
func sign(v int32) int16 { return int16(v>>31) | int16(uint32(-v)>>31) }

// adaptiveHistory has the last samples for an adaptive filter, and the values that the filter adds to its weights. The last
// sample is the first one. T is the type of the samples.
type adaptiveHistory[T int16 | int32] struct {
	order    int
	position int // The position of the last sample.
	samples  []T // Its length is two times the order. Thus the samples rarely move.
	steps    []int16
}

// newAdaptiveHistory makes a history that has only zeros.
//
// Parameters:
//   - order: the number of samples.
func newAdaptiveHistory[T int16 | int32](order int) adaptiveHistory[T] {
	return adaptiveHistory[T]{order, order, make([]T, 2*order), make([]int16, 2*order)}
}

// last returns the last samples and their steps.
func (h *adaptiveHistory[T]) last() (samples []T, steps []int16) {
	return h.samples[h.position:][:h.order], h.steps[h.position:][:h.order]
}

// add adds a sample.
//
// Parameters:
//   - sample, step: the sample and its step.
func (h *adaptiveHistory[T]) add(sample T, step int16) {
	if h.position == 0 {
		h.position = h.order
		copy(h.samples[h.order:], h.samples[:h.order])
		copy(h.steps[h.order:], h.steps[:h.order])
	}
	h.position--
	h.samples[h.position], h.steps[h.position] = sample, step
}

// adaptiveFilters is a list of adaptive filters. The implementations have different types of samples.
type adaptiveFilters interface {
	// read reads the parameters of the filters, and removes the old samples.
	//
	// Parameters:
	//   - r: the data.
	//   - hasWeights: the data has the first weights.
	read(r *bitio.Reader, hasWeights bool) error

	// setSpeed changes the size of the steps.
	//
	// Parameters:
	//   - speed: slowSpeed or fastSpeed.
	//   - isNew: change the steps in use. If not, the function changes the steps from the start of the memory, as FFmpeg does.
	setSpeed(speed int16, isNew bool)

	// apply adds the predictions to a block, and changes the weights.
	//
	// Parameters:
	//   - block: the samples.
	//   - limit: the largest sample, plus one.
	apply(block []int32, limit int32)
}

// adaptiveFilter is one filter.
type adaptiveFilter[T int16 | int32] struct {
	adaptiveHistory[T]
	shift   int
	weights []int16
}

// adaptiveList implements [adaptiveFilters].
type adaptiveList[T int16 | int32] struct {
	filters []adaptiveFilter[T]
	speed   int16
	adapt   func(weights []int16, samples []T, steps []int16, direction int16) int32
}

// read implements [adaptiveFilters].
func (l *adaptiveList[T]) read(r *bitio.Reader, hasWeights bool) error {
	l.filters = make([]adaptiveFilter[T], r.Bits(3)+1)
	for i := range l.filters {
		order := int(r.Bits(7)+1) * 8
		if order > maxAdaptiveOrder {
			return errBlock
		}
		l.filters[i].adaptiveHistory = newAdaptiveHistory[T](order)
		l.filters[i].weights = make([]int16, order)
	}
	for i := range l.filters {
		l.filters[i].shift = int(r.Bits(4))
	}
	if !hasWeights {
		return nil
	}
	for i := range l.filters {
		f := &l.filters[i]
		count := int(r.Bits(bits.Len(uint(f.order-1)))) + 1
		size := int(r.Bits(bits.Len(uint(f.shift)))) + 2
		for j := range count {
			w := r.Bits(size) << (32 - size) >> (30 - f.shift) // FFmpeg does not extend the sign.
			if j < f.order {
				f.weights[j] = int16(w)
			}
		}
	}
	return nil
}

// setSpeed implements [adaptiveFilters].
func (l *adaptiveList[T]) setSpeed(speed int16, isNew bool) {
	if l.speed == speed {
		return
	}
	l.speed = speed
	for i := range l.filters {
		f := &l.filters[i]
		steps := f.steps[:f.order]
		if isNew {
			_, steps = f.last()
		}
		for j := range steps {
			if speed == fastSpeed {
				steps[j] *= 2
			} else {
				steps[j] /= 2
			}
		}
	}
}

// apply implements [adaptiveFilters].
func (l *adaptiveList[T]) apply(block []int32, limit int32) {
	for i := len(l.filters) - 1; i >= 0; i-- {
		f := &l.filters[i]
		round := int32(1) << f.shift >> 1
		for j, v := range block {
			samples, steps := f.last()
			v += (round + l.adapt(f.weights, samples, steps, sign(v))) >> f.shift
			block[j] = v
			f.add(T(min(max(v, -limit), limit-1)), sign(v)*l.speed)
			_, steps = f.last()
			steps[f.order>>4] >>= 2 // The steps become smaller for old samples.
			steps[f.order>>3] >>= 1
		}
	}
}
