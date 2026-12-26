// WavPack lossless audio decoder
// Copyright (c) 2006,2011 Konstantin Shishkov
// Copyright (c) 2020 David Bryant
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

// Ported to Go from libavcodec/wavpack.c in FFmpeg 9.1.

package wavpack

// maxDistance is the largest distance between a sample and the old sample that predicts it.
const maxDistance = 8

// term is one step of the prediction. A stream has up to 16 of them.
type term struct {
	// kind selects the old samples:
	//   - 1 to 8: the sample at this distance.
	//   - 9 or more: a straight line through the last two samples. If the number is even, the line has the half slope.
	//   - below 1: the other channel. If the number is -1, the left channel comes first. If it is -3, both channels use the
	//     previous sample. For all other numbers, the right channel comes first.
	kind    int
	delta   int32 // The change of a weight after each sample.
	weights [2]int32
	history [2][maxDistance]int32
}

// apply multiplies a sample by a weight. T is int32 for samples with 16 bits, because the encoder uses the same size.
//
// Parameters:
//   - weight: the weight with 10 fractional bits.
//   - sample: the sample.
func apply[T int32 | int64](weight, sample int32) int32 {
	return int32((T(weight)*T(sample) + 512) >> 10)
}

// predict adds the prediction to the samples of all channels.
//
// Parameters:
//   - samples: the samples of each channel. There are one or two channels.
func predict[T int32 | int64](t *term, samples [][]int32) {
	if t.kind <= 0 && len(samples) == 2 {
		predictCross[T](t, samples[0], samples[1])
		return
	}
	for ch, s := range samples {
		if t.kind > maxDistance {
			t.weights[ch] = predictLine[T](s, &t.history[ch], t.weights[ch], t.delta, t.kind&1 != 0)
		} else {
			t.weights[ch] = predictDistance[T](s, &t.history[ch], t.weights[ch], t.delta, (t.kind-1)&7+1)
		}
	}
}

// adapt changes a weight. The direction depends on the signs of the difference and of the old sample.
//
// Parameters:
//   - weight: the weight.
//   - delta: the size of the change.
//   - old: the old sample.
//   - difference: the difference between the new sample and the prediction.
func adapt(weight, delta, old, difference int32) int32 {
	if old == 0 || difference == 0 {
		return weight
	}
	sign := (old ^ difference) >> 31
	return weight + (delta ^ sign - sign)
}

// adaptLimited is [adapt] with a limit for the weight.
//
// Parameters: refer to [adapt].
func adaptLimited(weight, delta, old, difference int32) int32 {
	const limit = 1024
	switch {
	case old == 0 || difference == 0:
		return weight
	case old^difference < 0:
		return max(weight-delta, -limit)
	default:
		return min(weight+delta, limit)
	}
}

// predictDistance adds the prediction from the sample at a distance. The result is the new weight.
//
// Parameters:
//   - samples: the samples.
//   - history: the samples before them. The first one has the largest distance.
//   - weight, delta: refer to [adapt].
//   - distance: the distance.
func predictDistance[T int32 | int64](samples []int32, history *[maxDistance]int32, weight, delta int32, distance int) int32 {
	first := min(distance, len(samples))
	for i, v := range samples[:first] {
		old := history[i]
		samples[i] = v + apply[T](weight, old)
		weight = adapt(weight, delta, old, v)
	}
	for i, old := range samples[:len(samples)-first] {
		// The loop has already changed the old sample, because "range" reads each value when it is necessary.
		v := samples[i+first]
		samples[i+first] = v + apply[T](weight, old)
		weight = adapt(weight, delta, old, v)
	}
	return weight
}

// predictLine adds the prediction from a straight line through the last two samples. The result is the new weight.
//
// Parameters:
//   - samples: the samples.
//   - history: the sample before them, and the one before that.
//   - weight, delta: refer to [adapt].
//   - isFull: false for a line with the half slope.
func predictLine[T int32 | int64](samples []int32, history *[maxDistance]int32, weight, delta int32, isFull bool) int32 {
	last, previous := history[0], history[1]
	for i, v := range samples {
		var old int32
		if isFull {
			old = 2*last - previous
		} else {
			old = (3*last - previous) >> 1
		}
		s := v + apply[T](weight, old)
		weight = adapt(weight, delta, old, v)
		samples[i], last, previous = s, s, last
	}
	return weight
}

// predictCross adds the prediction from the other channel.
//
// Parameters:
//   - left, right: the samples.
func predictCross[T int32 | int64](t *term, left, right []int32) {
	right = right[:len(left)]
	a, b := t.weights[0], t.weights[1]
	lastRight, lastLeft := t.history[0][0], t.history[1][0]
	for i, l := range left {
		r := right[i]
		if t.kind == -1 {
			newLeft := l + apply[T](a, lastRight)
			a = adaptLimited(a, t.delta, lastRight, l)
			newRight := r + apply[T](b, newLeft)
			b = adaptLimited(b, t.delta, newLeft, r)
			left[i], right[i], lastRight = newLeft, newRight, newRight
			continue
		}
		newRight := r + apply[T](b, lastLeft)
		b = adaptLimited(b, t.delta, lastLeft, r)
		old := newRight
		if t.kind == -3 {
			old, lastRight = lastRight, newRight
		}
		lastLeft = l + apply[T](a, old)
		a = adaptLimited(a, t.delta, old, l)
		left[i], right[i] = lastLeft, newRight
	}
}
