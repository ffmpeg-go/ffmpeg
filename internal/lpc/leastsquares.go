// linear least squares model
// Copyright (c) 2006 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavutil/lls.c in FFmpeg 9.1.

package lpc

import "math"

// leastSquares finds the linear function that has the smallest error for a set of points.
type leastSquares struct {
	covariance   [MaxOrder + 1][MaxOrder + 1]float64
	coefficients [MaxOrder][MaxOrder]float64 // Element i has the function with i+1 variables.
	variance     [MaxOrder]float64
	count        int // The number of variables.
}

// update adds a point.
//
// Parameters:
//   - variables: the result of the function, and then its variables.
func (m *leastSquares) update(variables []float64) {
	for i, v := range variables {
		row := m.covariance[i][i:len(variables)]
		for j, w := range variables[i:] {
			row[j] += float64(v * w)
		}
	}
}

// solve calculates the coefficients.
//
// Parameters:
//   - threshold: a smaller number on the diagonal becomes 1.
//   - low: the index of the first function to calculate.
func (m *leastSquares) solve(threshold float64, low int) {
	// The factor of the covariance uses the memory below the diagonal. Each index is one position lower than in m.covariance.
	factor := func(i, j int) *float64 { return &m.covariance[i+1][j] }
	covariance := func(i, j int) float64 { return m.covariance[i+1][j+1] }
	result := &m.covariance[0]
	for i := range m.count {
		for j := i; j < m.count; j++ {
			sum := covariance(i, j)
			for k := range i {
				sum -= float64(*factor(i, k) * *factor(j, k))
			}
			if i == j {
				if sum < threshold {
					sum = 1
				}
				*factor(i, i) = math.Sqrt(sum)
			} else {
				*factor(j, i) = sum / *factor(i, i)
			}
		}
	}
	for i := range m.count {
		sum := result[i+1]
		for k := range i {
			sum -= float64(*factor(i, k) * m.coefficients[0][k])
		}
		m.coefficients[0][i] = sum / *factor(i, i)
	}
	for j := m.count - 1; j >= low; j-- {
		c := &m.coefficients[j]
		for i := j; i >= 0; i-- {
			sum := m.coefficients[0][i]
			for k := i + 1; k <= j; k++ {
				sum -= float64(*factor(k, i) * c[k])
			}
			c[i] = sum / *factor(i, i)
		}
		m.variance[j] = result[0]
		for i := range j + 1 {
			sum := float64(c[i]*covariance(i, i)) - float64(2*result[i+1])
			for k := range i {
				sum += float64(float64(2*c[k]) * covariance(k, i))
			}
			m.variance[j] += float64(c[i] * sum)
		}
	}
}

// evaluate returns the value of a function.
//
// Parameters:
//   - variables: the variables.
//   - index: the function.
func (m *leastSquares) evaluate(variables []float64, index int) float64 {
	sum := 0.0
	for i, c := range m.coefficients[index][:index+1] {
		sum += float64(c * variables[i])
	}
	return sum
}
