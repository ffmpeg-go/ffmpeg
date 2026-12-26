// libSoX Library Public Interface
// Copyright 1999-2012 Chris Bagwell and SoX Contributors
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

// Ported to Go from src/sox_ng.h and src/util.h in sox_ng 14.9.0.1.

package effect

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// These are the limits of a sample.
const (
	MaxSample = math.MaxInt32
	MinSample = math.MinInt32

	// Scale is the number of steps between silence and the full level.
	Scale = 1 << 31
)

// Round changes a value to the nearest sample. It counts the values that are too large.
//
// Parameters:
//   - value: the value, where [Scale] is the full level.
//   - clips: the counter.
func Round(value float64, clips *int64) int32 {
	if value < 0 {
		if value <= MinSample-.5 {
			*clips++
			return MinSample
		}
		return int32(float64(value) - .5)
	}
	if value >= MaxSample+.5 {
		*clips++
		return MaxSample
	}
	return int32(float64(value) + .5) // The conversion keeps the product of the caller separate.
}

// Truncate removes the fraction of a value. It counts the values that are too large.
//
// Parameters: refer to [Round].
func Truncate(value float64, clips *int64) int32 {
	if value > MaxSample {
		*clips++
		return MaxSample
	}
	if value < MinSample {
		*clips++
		return MinSample
	}
	return int32(value)
}

// RoundEven is the same as [Round], but if a value is in the middle between two samples, it selects the even one.
//
// Parameters: refer to Round.
func RoundEven(value float64, clips *int64) int32 {
	value = math.RoundToEven(value)
	if value > MaxSample {
		*clips++
		return MaxSample
	}
	if value < MinSample {
		*clips++
		return MinSample
	}
	return int32(value)
}

// Store changes values to samples with [RoundEven].
//
// Parameters:
//   - out: gets the samples.
//   - values: the values. There must be at least one for each sample.
//   - clips: refer to Round.
func Store(out []int32, values []float64, clips *int64) {
	values = values[:len(out)]
	for i := range out {
		out[i] = RoundEven(values[i], clips)
	}
}

// Load changes samples to values, where [Scale] is the full level.
//
// Parameters:
//   - values: gets the values. There must be space for each sample.
//   - in: the samples.
func Load(values []float64, in []int32) {
	values = values[:len(in)]
	for i, v := range in {
		values[i] = float64(v)
	}
}

// FromFloat changes a value to the nearest sample. It is different from [Round] only at the full level: it does not count
// a value that is exactly 1.
//
// Parameters:
//   - value: the value, where 1 is the full level.
//   - clips: the counter.
func FromFloat(value float64, clips *int64) int32 {
	if value == 1 {
		return MaxSample
	}
	return Round(value*Scale, clips)
}

// FromFloat32 changes a value to a sample. It removes the fraction. Refer to [FromFloat].
//
// Parameters: refer to FromFloat.
func FromFloat32(value float32, clips *int64) int32 {
	if value == 1 {
		return MaxSample
	}
	return Truncate(float64(value)*Scale, clips)
}

// ToFloat32 changes a sample to a value where 1 is the full level. It counts the samples that this format cannot show.
//
// Parameters:
//   - sample: the sample.
//   - clips: the counter.
func ToFloat32(sample int32, clips *int64) float32 {
	if sample > MaxSample-64 {
		*clips++
		return 1
	}
	return float32(float64((sample+64)&^127) * (1. / Scale))
}

// FromDecibels changes a level in decibels to a factor.
//
// Parameters:
//   - level: the level.
func FromDecibels(level float64) float64 { return libm.Exp(level * math.Ln10 * 0.05) }

// Random is a generator of random numbers from "Numerical Recipes in C". All effects of a chain use the same one. It starts
// with zero, as SoX does with the option -R, so each run gives the same output.
type Random int32

// Next returns a random number with all bits.
func (r *Random) Next() int32 {
	*r = *r*1664525 + 1013904223
	return int32(*r)
}

// Float returns a random number from -1 to 1.
func (r *Random) Float() float64 { return float64(r.Next()) * (1. / Scale) }
