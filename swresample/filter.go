// audio resampling
// Copyright (c) 2004-2012 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libswresample/resample.c in FFmpeg 9.1.

package swresample

import (
	"errors"
	"math"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// filter changes the sample rate with a polyphase filter.
//
// The input goes into the queue. Each output sample is the product of the filter and the start of the queue.
// The position between two input samples selects the phase of the filter.
type filter[T sample] struct {
	arithmetic *arithmetic[T]
	kernels    products[T]
	options    *Options

	factor           float64 // The cutoff frequency relative to the input rate.
	length           int     // The number of coefficients in a phase.
	stride           int     // The length with padding.
	phases           int
	phasesForStretch int // The number of phases that is necessary for a change of the speed.
	bank             []T // The coefficients of all phases, and of the first phase again at the end.

	// The position increases by step/unit phases for each output sample.
	unit, step, usualStep int
	index, fraction       int // The position is index + fraction/unit, in phases.
	stretchLeft           int // The number of output samples until the speed is normal again, or zero.
}

// newFilter makes a filter.
//
// Parameters:
//   - a: the operations for the samples.
//   - outRate, inRate: the sample rates.
//   - o: the options.
func newFilter[T sample](a *arithmetic[T], outRate, inRate int, o *Options) (*filter[T], error) {
	cutoff := o.Cutoff
	if cutoff == 0 {
		cutoff = 0.97
	}
	f := &filter[T]{arithmetic: a, kernels: a.products.Best, options: o}
	f.factor = min(float64(outRate)*cutoff/float64(inRate), 1)
	if float64(o.FilterSize)/f.factor > math.MaxInt32/256 {
		return nil, errors.New("the resampling filter is too long")
	}
	f.length = max(int(math.Ceil(float64(o.FilterSize)/f.factor)), 1)
	if f.length > 1 {
		f.length += f.length & 1
	}
	f.stride = (f.length + 7) &^ 7

	f.phases = 1 << o.PhaseShift
	f.phasesForStretch = f.phases
	if o.ExactRational {
		if exact, _ := avutil.Reduce(int64(outRate), int64(inRate), math.MaxInt32); exact.Num <= f.phases {
			f.phasesForStretch = exact.Num * (f.phases / exact.Num)
			f.phases = exact.Num
		}
	}
	if err := f.setStep(int64(outRate), int64(inRate)*int64(f.phases)); err != nil {
		return nil, err
	}
	f.index = -f.phases * ((f.length - 1) / 2)
	f.build()
	return f, nil
}

// setStep selects the distance between two output samples.
//
// Parameters:
//   - unit, step: the distance is step/unit phases.
func (f *filter[T]) setStep(unit, step int64) error {
	r, exact := avutil.Reduce(unit, step, math.MaxInt32/2)
	if !exact {
		return errors.New("the resampler does not support the ratio of the sample rates")
	}
	f.unit, f.step = r.Num, r.Den
	for f.unit < 1<<20 && f.step < 1<<20 {
		f.unit, f.step = 2*f.unit, 2*f.step
	}
	f.usualStep = f.step
	return nil
}

// build calculates the coefficients of all phases.
func (f *filter[T]) build() {
	taps, phases := f.length, f.phases
	f.bank = make([]T, f.stride*(phases+1))
	values := make([]float64, taps)
	center := (taps - 1) / 2
	// If the number of phases is even, the second half of the phases is a mirror image of the first half.
	mirror := phases%2 == 0
	count := phases
	if mirror {
		count = phases/2 + 1
	}
	norm := 0.0
	for phase := range count {
		// Without a decrease of the rate, one sine is sufficient for the full phase.
		sine := 0.0
		if f.factor == 1 {
			sine = libm.Sin(math.Pi * float64(phase) / float64(phases))
			if center&1 == 0 {
				sine = -sine
			}
		}
		for i := range values {
			distance := float64(i-center) - float64(phase)/float64(phases)
			values[i] = f.window(distance, sine)
			sine = -sine
			if phase == 0 {
				norm += values[i]
			}
		}
		for i, v := range values {
			c := f.arithmetic.coefficient(v, norm)
			f.bank[phase*f.stride+i] = c
			if mirror {
				f.bank[(phases-phase)*f.stride+taps-1-i] = c
			}
		}
	}
	// The phase after the last phase is the first phase, one sample later.
	last := f.bank[phases*f.stride:]
	copy(last[1:], f.bank[:f.stride-1])
	last[0] = f.bank[f.stride-1]
}

// window returns one coefficient, before the division by the sum of all coefficients.
//
// Parameters:
//   - distance: the distance from the center of the filter, in input samples.
//   - sine: the sine of pi*distance, if the factor is 1.
func (f *filter[T]) window(distance, sine float64) float64 {
	x := float64(math.Pi * distance * f.factor)
	y := 1.0
	switch {
	case x == 0:
	case f.factor == 1:
		y = sine / x
	default:
		y = libm.Sin(x) / x
	}
	// The conversions to float64 prevent fused operations.
	width := f.factor * float64(f.length)
	switch f.options.FilterType {
	case FilterCubic:
		const d = -0.5 // The derivative at a distance of 1.
		x = math.Abs(distance * f.factor)
		square := float64(x * x)
		cube := float64(square * x)
		if x < 1 {
			return 1 - float64(float64(3*x)*x) + float64(float64(2*x)*x*x) + float64(d*(cube-square))
		}
		return d * (-4 + float64(8*x) - float64(float64(5*x)*x) + cube)
	case FilterBlackmanNuttall:
		t := -libm.Cos(2 * x / width)
		return y * (0.3635819 - float64(0.4891775*t) + float64(0.1365995*(float64(2*t*t)-1)) -
			float64(0.0106411*(float64(4*t*t*t)-float64(3*t))))
	default:
		w := 2 * x / float64(width*math.Pi)
		return y * libm.BesselI0(f.options.KaiserBeta*math.Sqrt(max(1-float64(w*w), 0)))
	}
}

// start puts a mirror image of the first samples before the queue, so that the first output sample has the
// time of the first input sample.
//
// Parameters:
//   - q: the queue with the input.
//
// The result is false if more input is necessary.
func (f *filter[T]) start(q *queue[T]) bool {
	if f.index >= 0 {
		return true
	}
	if q.count() <= f.length {
		return false
	}
	before := 0
	for f.index < 0 {
		before++
		f.index += f.phases
	}
	q.mirrorStart(before)
	return true
}

// run calculates as many samples as possible.
//
// Parameters:
//   - dst: receives the new samples. The function adds them to the end.
//   - q: the queue with the input. The function removes the samples that are not necessary again.
func (f *filter[T]) run(dst planes[T], q *queue[T]) {
	if !f.start(q) {
		return
	}
	for {
		// Do not go past the point where the speed changes.
		count := f.available(q.count())
		if f.stretchLeft > 0 {
			count = min(count, f.stretchLeft)
		}
		if count <= 0 {
			return
		}
		var index, fraction, used int
		for c := range dst {
			old := len(dst[c])
			dst[c] = grow(dst[c], count)
			if f.length == 1 && f.phases == 1 {
				index, fraction, used = f.nearest(dst[c][old:], q.channel(c))
			} else {
				index, fraction, used = f.convolve(dst[c][old:], q.channel(c))
			}
		}
		if excess := used - q.count(); excess > 0 {
			// The next output sample is after the end of the queue.
			index, used = index+excess*f.phases, q.count()
		}
		f.index, f.fraction = index, fraction
		q.discard(used)
		if f.stretchLeft > 0 {
			if f.stretchLeft -= count; f.stretchLeft == 0 {
				f.step = f.usualStep
			}
		}
	}
}

// available returns the number of output samples that the filter can calculate.
//
// Parameters:
//   - count: the number of samples in the queue.
func (f *filter[T]) available(count int) int {
	count = min(count, math.MaxInt64/2/f.phases/f.unit)
	end := (1 + count - f.length) * f.phases
	return ((end-f.index)*f.unit - f.fraction + f.step - 1) / f.step
}

// convolve calculates samples of one channel.
//
// Parameters:
//   - dst: the output.
//   - src: the input.
//
// The results are the new position and the number of input samples before it.
func (f *filter[T]) convolve(dst, src []T) (index, fraction, used int) {
	whole, part := f.step/f.unit, f.step%f.unit
	used, index = f.index/f.phases, f.index%f.phases
	fraction = f.fraction
	linear := f.options.Linear && (fraction != 0 || part != 0)
	for i := range dst {
		samples, coefficients := src[used:used+f.length], f.bank[index*f.stride:][:2*f.stride:2*f.stride]
		if linear {
			dst[i] = f.kernels.linear(samples, coefficients[:f.stride], coefficients[f.stride:], fraction, f.unit)
		} else {
			dst[i] = f.kernels.common(samples, coefficients[:f.stride])
		}
		fraction += part
		index += whole
		if fraction >= f.unit {
			fraction -= f.unit
			index++
		}
		for index >= f.phases {
			index -= f.phases
			used++
		}
	}
	return index, fraction, used
}

// nearest selects samples of one channel without a filter.
//
// Parameters and results: refer to [filter.convolve].
func (f *filter[T]) nearest(dst, src []T) (index, fraction, used int) {
	position := (1<<32)*f.fraction/f.unit + (1<<32)*f.index + 1
	increment := (1<<32)*f.step/f.unit + 1
	for i := range dst {
		dst[i] = src[position>>32]
		position += increment
	}
	total := f.fraction + len(dst)*(f.step%f.unit)
	return 0, total % f.unit, f.index + len(dst)*(f.step/f.unit) + total/f.unit
}

// stretch changes the speed for a short time.
//
// Parameters:
//   - samples: the number of output samples to add. A negative number removes samples.
//   - distance: the number of output samples for the change, or zero for the normal speed.
func (f *filter[T]) stretch(samples, distance int) error {
	if distance != 0 && samples != 0 && f.phases != f.phasesForStretch {
		// The position can now be between two exact phases. Thus more phases are necessary.
		ratio := f.phasesForStretch / f.phases
		if err := f.setStep(int64(f.unit), int64(f.usualStep)*int64(ratio)); err != nil {
			return err
		}
		f.index *= ratio
		f.phases = f.phasesForStretch
		f.build()
	}
	f.stretchLeft, f.step = distance, f.usualStep
	if distance != 0 {
		f.step -= f.usualStep * samples / distance
	}
	return nil
}

// delay returns the time from the first sample in the queue that has an effect until the end of the queue.
//
// Parameters:
//   - queued: the number of samples in the queue.
//   - inRate: the input rate.
//   - base: the number of units in a second.
func (f *filter[T]) delay(queued, inRate int, base int64) int64 {
	n := int64(((queued-(f.length-1)/2)*f.phases-f.index)*f.unit - f.fraction)
	return avutil.Rescale(n, base, int64(inRate)*int64(f.unit)*int64(f.phases), avutil.RoundNearest)
}
