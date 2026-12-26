// the algorithm of the filter aap
// Copyright (c) 2023 Paul B Mahol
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

// Ported to Go from libavfilter/af_aap.c and libavfilter/aap_template.c in FFmpeg 9.1.

package sound

import "math"

// affineProjection is the algorithm "affine projection". It corrects the coefficients with several of the last errors, not only with
// the last one.
type affineProjection[F real] struct {
	history[F]
	speed, start F
	length       int        // The number of errors.
	input        history[F] // The samples for all errors. Only the samples of this history are in use.
	errors       history[F]
	relations    []F   // A matrix with the products of the samples at different times.
	rows, turned [][]F // The rows of the matrix for the decomposition, and the rows of its inverse.
	sources      []int // The row of relations for each item of rows. As in FFmpeg, an exchange also has an effect on the next samples.
	order        []int // The index of each row before the exchanges for the current sample.
	weights      []F
}

// newAffineProjection returns a function that makes a predictor.
//
// Parameters:
//   - order: the number of coefficients.
//   - length: the number of errors.
//   - speed: the part of the correction that the filter applies.
//   - start: the value that prevents a division by zero.
func newAffineProjection[F real](order, length int, speed, start float32) func() predictor[F] {
	return func() predictor[F] {
		a := &affineProjection[F]{
			history: newHistory[F](order, 0), input: newHistory[F](length+order, 0), errors: newHistory[F](length, 0),
			speed: F(speed), start: F(start), length: length, relations: make([]F, length*length),
			rows: make([][]F, length), turned: make([][]F, length), sources: make([]int, length), order: make([]int, length), weights: make([]F, length),
		}
		for i := range length {
			a.rows[i], a.turned[i] = make([]F, length), make([]F, length)
			a.sources[i] = i
		}
		return a
	}
}

// predict implements [predictor].
func (a *affineProjection[F]) predict(x, desired F) F {
	_, turned := a.add(x)
	var result F
	for i, c := range turned {
		result += F(a.samples[i] * c)
	}
	samples, _ := a.input.add(x)
	errors, _ := a.errors.add(desired - result)

	// Except in the first row, each value is the value for the previous sample one row and one column earlier.
	for i := a.length*a.length - 1; i > a.length; i-- {
		a.relations[i] = a.relations[i-a.length-1]
	}
	for i := range a.length {
		var sum F
		for k, v := range samples[:a.history.order] {
			sum += F(v * samples[i+k])
		}
		a.relations[i], a.relations[i*a.length] = sum, sum
	}
	a.invert()
	for i, row := range a.turned {
		var sum F
		for k, v := range row {
			sum += F(v * errors[k])
		}
		a.weights[i] = sum
	}
	order := a.history.order
	for i := range order {
		var sum F
		for k, v := range samples[i:][:a.length] {
			sum += F(v * a.weights[k])
		}
		c := a.coefficients[i] + F(a.speed*sum)
		a.coefficients[i], a.coefficients[i+order] = c, c
	}
	return result
}

// invert calculates the inverse of the matrix with the relations. It divides the matrix into two triangles.
func (a *affineProjection[F]) invert() {
	least := F(float32(0.00001))
	n := a.length
	for i := range n {
		source := a.sources[i]
		copy(a.rows[i], a.relations[source*n:][:n])
		a.rows[i][source] += a.start
		a.order[i] = i
	}
	for i := range n {
		largest, pivot := F(0), i
		for k := i; k < n; k++ {
			if v := F(math.Abs(float64(a.rows[k][i]))); v > largest {
				largest, pivot = v, k
			}
		}
		if largest < least {
			break
		}
		a.rows[i], a.rows[pivot] = a.rows[pivot], a.rows[i]
		a.order[i], a.order[pivot] = a.order[pivot], a.order[i]
		a.sources[i], a.sources[pivot] = a.sources[pivot], a.sources[i]
		upper := a.rows[i]
		for _, row := range a.rows[i+1:] {
			row[i] /= upper[i]
			for k := i + 1; k < n; k++ {
				row[k] -= F(row[i] * upper[k])
			}
		}
	}
	for column := range n {
		for i, row := range a.rows {
			v := F(0)
			if a.order[i] == column {
				v = 1
			}
			for k := range i {
				v -= F(row[k] * a.turned[k][column])
			}
			a.turned[i][column] = v
		}
		for i := n - 1; i >= 0; i-- {
			v := a.turned[i][column]
			for k := i + 1; k < n; k++ {
				v -= F(a.rows[i][k] * a.turned[k][column])
			}
			a.turned[i][column] = v / a.rows[i][i]
		}
	}
}
