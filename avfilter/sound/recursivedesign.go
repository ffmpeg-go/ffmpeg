// the calculation of the coefficients for the filter aiir
// Copyright (c) 2018 Paul B Mahol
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

// Ported to Go from libavfilter/af_aiir.c in FFmpeg 9.1.

package sound

import (
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/internal/cscan"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// root is a zero or a pole of a filter, as a complex number. The type complex128 is not applicable, because the compiler can calculate
// the products of its numbers with a different accuracy.
type root struct{ re, im float64 }

// used is the value of a root that is in a section.
var used = root{math.NaN(), math.NaN()}

// isUsed tells if the root is in a section.
func (r root) isUsed() bool { return r.re != r.re || r.im != r.im }

// distance returns the absolute value of the difference between two roots.
//
// Parameters:
//   - other: the second root.
func (r root) distance(other root) float64 { return libm.Hypot(r.re-other.re, r.im-other.im) }

// fromPolar converts an absolute value and an angle to a root.
//
// Parameters:
//   - radius: the absolute value.
//   - angle: the angle in radians.
func fromPolar(radius, angle float64) root {
	return root{float64(radius * libm.Cos(angle)), float64(radius * libm.Sin(angle))}
}

// readCoefficients reads the options for all channels and calculates the coefficients.
func (r *recursiveFilter) readCoefficients() error {
	gains, zeros, poles := channelTexts(r.gains), channelTexts(r.zeros), channelTexts(r.poles)
	if len(gains) == 0 || len(zeros) == 0 || len(poles) == 0 {
		return errors.New("there are no coefficients")
	}
	for i := range r.channels {
		c := &r.channels[i]
		text := gains[min(i, len(gains)-1)]
		if cscan.Scan(text, "%f", &c.gain) != 1 || c.gain-c.gain != 0 {
			return fmt.Errorf("the gain %q is not correct", text)
		}
		var err error
		if c.poles, c.denominator, err = r.readList(poles[min(i, len(poles)-1)]); err != nil {
			return err
		}
		if c.zeros, c.numerator, err = r.readList(zeros[min(i, len(zeros)-1)]); err != nil {
			return err
		}
		for n, pole := range c.poles {
			if r.form > recursiveDigital && libm.Hypot(pole.re, pole.im) >= 1 {
				r.context.Log("pole %d at channel %d is unstable", n, i)
				break
			}
		}
	}
	return nil
}

// channelTexts divides the text of an option into the parts for the channels. The last part is for all other channels.
//
// Parameters:
//   - text: the text.
func channelTexts(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool { return r == '|' })
}

// readList reads the coefficients of a channel. The first result has pairs of coefficients.
//
// Parameters:
//   - text: the text. There is a space between two coefficients.
func (r *recursiveFilter) readList(text string) (roots []root, coefficients []float64, err error) {
	roots, coefficients = make([]root, strings.Count(text, " ")+1), make([]float64, strings.Count(text, " ")+1)
	for i, field := range strings.FieldsFunc(text, func(r rune) bool { return r == ' ' }) {
		v := &roots[i]
		wanted, count := 1, 0
		if r.form > recursiveDigital {
			wanted, count = 2, cscan.Scan(field, "%f %f", &v.re, &v.im)
		} else {
			count = cscan.Scan(field, "%f", &coefficients[i])
		}
		if count != wanted || v.re-v.re != 0 || v.im-v.im != 0 || coefficients[i]-coefficients[i] != 0 {
			return nil, nil, fmt.Errorf("the coefficient %q is not correct", field)
		}
		switch r.form {
		case recursiveRadians:
			*v = fromPolar(v.re, v.im)
		case recursiveDegrees:
			*v = fromPolar(v.re, math.Pi*v.im/180)
		case recursiveAnalogRoots:
			*v = fromPolar(libm.Exp(v.re), v.im)
		}
	}
	switch r.form {
	case recursiveAnalog:
		coefficients = analogToDigital(coefficients)
	case recursiveLattice:
		// As in FFmpeg, the picture shows the coefficients of a lattice as if they are zeros and poles.
		for i := range (len(roots) + 1) / 2 {
			if roots[i].re = coefficients[2*i]; 2*i+1 < len(roots) {
				roots[i].im = coefficients[2*i+1]
			}
		}
	}
	return roots, coefficients, nil
}

// analogToDigital converts the polynomial of an analog filter with the bilinear transform.
//
// Parameters:
//   - a: the coefficients of the polynomial.
func analogToDigital(a []float64) []float64 {
	order := len(a) - 1
	factorials := make([]float64, order+1)
	for i := range factorials {
		factorials[i] = 1
		if i > 0 {
			factorials[i] = float64(i) * factorials[i-1]
		}
	}
	out := make([]float64, order+1)
	for n := range out {
		for i, v := range a {
			sum := 0.0
			for k := max(n-order+i, 0); k <= min(i, n); k++ {
				term := factorials[i] * factorials[order-i] / (factorials[k] * factorials[i-k] * factorials[n-k] * factorials[order-i-n+k])
				if k&1 != 0 {
					term = -term
				}
				sum += term
			}
			out[n] += float64(v * math.Ldexp(1, i) * sum)
		}
	}
	return out
}

// expandRoots returns the coefficients of the polynomial that has the given roots. The first coefficient is 1.
//
// Parameters:
//   - roots: the roots.
func expandRoots(roots []root) ([]float64, error) {
	n := len(roots)
	products := make([]root, n+1)
	products[n].re = 1
	for i, r := range roots {
		for j := n - i - 1; j < n; j++ {
			v := products[j+1]
			products[j].re -= float64(v.re*r.re) - float64(v.im*r.im)
			products[j].im -= float64(v.re*r.im) + float64(r.re*v.im)
		}
	}
	out := make([]float64, n+1)
	for i, v := range products {
		const epsilon = 0x1p-23
		if math.Abs(v.im) > epsilon {
			return nil, errors.New("the zeros or the poles are not pairs of conjugate numbers")
		}
		out[n-i] = v.re
	}
	return out, nil
}

// normalize changes the gain for the frequency 0 to 1.
//
// Parameters:
//   - c: the channel.
func (r *recursiveFilter) normalize(c *recursiveChannel) {
	if !r.unity {
		return
	}
	numerator, denominator := 0.0, 0.0
	for _, v := range c.numerator {
		numerator += v
	}
	for _, v := range c.denominator {
		denominator += v
	}
	if numerator > 1e-6 {
		factor := denominator / numerator
		for i := range c.numerator {
			c.numerator[i] *= factor
		}
	}
}

// split makes sections of the order 2 from the zeros and the poles. Each section gets the pole with the largest absolute value and the
// nearest zero.
//
// Parameters:
//   - unity: change the gain of each section for the frequency 0 to 1.
func (c *recursiveChannel) split(unity bool) error {
	c.sections = make([]recursiveSection, (max(len(c.poles), len(c.zeros))+1)/2)
	zeros, poles := append([]root(nil), c.zeros...), append([]root(nil), c.poles...)
	for i := range c.sections {
		largest := 0.0
		pole := pairOfRoots(poles, func(r root) bool {
			size := libm.Hypot(r.re, r.im)
			if size <= largest {
				return false
			}
			largest = size
			return true
		})
		if pole[1] < 0 {
			return errors.New("there are not sufficient poles that are pairs of conjugate numbers")
		}
		nearest := math.MaxFloat64
		zero := pairOfRoots(zeros, func(r root) bool {
			distance := poles[pole[0]].distance(r)
			if distance >= nearest {
				return false
			}
			nearest = distance
			return true
		})
		if zero[1] < 0 {
			return errors.New("there are not sufficient zeros that are pairs of conjugate numbers")
		}
		// A real pole with a real zero makes a section of the order 1.
		sectionPoles, sectionZeros := []root{poles[pole[0]], {}}, []root{zeros[zero[0]], {}}
		if pole[0] != pole[1] || zero[0] != zero[1] {
			sectionPoles[1], sectionZeros[1] = poles[pole[1]], zeros[zero[1]]
		}
		numerator, err := expandRoots(sectionZeros)
		if err != nil {
			return err
		}
		denominator, err := expandRoots(sectionPoles)
		if err != nil {
			return err
		}
		for j := range 2 {
			poles[pole[j]], zeros[zero[j]] = used, used
		}
		section := &c.sections[i]
		copy(section.numerator[:], numerator)
		copy(section.denominator[:], denominator)
		b, a := &section.numerator, section.denominator
		factor := 1.0
		if sum := b[0] + b[1] + b[2]; unity && math.Abs(sum) > 1e-6 {
			factor = (a[0] + a[1] + a[2]) / sum
		}
		for j := range b {
			b[j] *= factor
			if i == 0 {
				b[j] *= c.gain
			}
		}
	}
	return nil
}

// pairOfRoots selects a root and its conjugate number. For a real root, the two indices are equal. An index is -1 if there is no root.
//
// Parameters:
//   - roots: the roots.
//   - better: tells if a root is better than the roots before it.
func pairOfRoots(roots []root, better func(r root) bool) (pair [2]int) {
	pair = [2]int{-1, -1}
	for i, r := range roots {
		if !r.isUsed() && better(r) {
			pair[0] = i
		}
	}
	for i, r := range roots {
		if pair[0] >= 0 && r.re == roots[pair[0]].re && r.im == -roots[pair[0]].im {
			pair[1] = i
			break
		}
	}
	return pair
}

// makeParallel changes the sections from the serial structure to the parallel structure. Both have the same impulse response.
func (c *recursiveChannel) makeParallel() {
	n := 2 * len(c.sections)
	impulse, serial := make([]float64, n+1), make([]float64, n+1)
	impulse[0] = 1
	copy(serial, impulse)
	for i := range c.sections {
		c.sections[i].impulse(serial, c.sections[i].numerator)
	}
	// Each section adds its impulse response, and the same response one sample later. Find the factors for these responses.
	responses := make([][]float64, n)
	for i := range c.sections {
		response := append([]float64(nil), impulse[:n]...)
		c.sections[i].impulse(response, [3]float64{1})
		responses[2*i], responses[2*i+1] = response, append([]float64{0}, response[:n-1]...)
	}
	factors := solveResponses(responses, serial[1:])
	c.direct = serial[0]
	for i := range c.sections {
		c.sections[i].numerator = [3]float64{0, factors[2*i], factors[2*i+1]}
	}
}

// impulse filters samples with a section that has no state.
//
// Parameters:
//   - samples: the samples, which the function changes.
//   - b: the coefficients for the input.
func (s *recursiveSection) impulse(samples []float64, b [3]float64) {
	first, second, a := 0.0, 0.0, &s.denominator
	for i, in := range samples {
		out := float64(in*b[0]) + first
		first = float64(b[1]*in) + second - float64(a[1]*out)
		second = float64(b[2]*in) - float64(a[2]*out)
		samples[i] = out
	}
}

// solveResponses returns the factors for which the sum of the columns is equal to a vector. It uses the LU decomposition.
//
// Parameters:
//   - columns: the columns of a square matrix.
//   - vector: the vector.
func solveResponses(columns [][]float64, vector []float64) []float64 {
	n := len(columns)
	lu := make([][]float64, n)
	for i := range lu {
		lu[i] = make([]float64, n)
	}
	product := func(row, column, count int) (sum float64) {
		for k := range count {
			sum += float64(lu[row][k] * lu[k][column])
		}
		return sum
	}
	for i := range n {
		for j := i; j < n; j++ {
			lu[i][j] = columns[j][i] - product(i, j, i)
		}
		for j := i + 1; j < n; j++ {
			lu[j][i] = 1 / lu[i][i] * (columns[i][j] - product(j, i, i))
		}
	}
	values := make([]float64, n)
	for i := range n {
		sum := 0.0
		for k, v := range values[:i] {
			sum += float64(lu[i][k] * v)
		}
		values[i] = vector[i] - sum
	}
	for i := n - 1; i >= 0; i-- {
		sum := 0.0
		for k := i + 1; k < n; k++ {
			sum += float64(lu[i][k] * values[k])
		}
		values[i] = 1 / lu[i][i] * (values[i] - sum)
	}
	return values
}

// response returns the gain and the phase for a frequency.
//
// Parameters:
//   - w: the frequency in radians for each sample.
//   - polynomials: use the polynomials. If not, use the zeros and the poles.
func (c *recursiveChannel) response(w float64, polynomials bool) (magnitude, phase float64) {
	if polynomials {
		sum := func(coefficients []float64) (v root) {
			for i, coefficient := range coefficients {
				v.re += float64(libm.Cos(float64(-i)*w) * coefficient)
				v.im += float64(libm.Sin(float64(-i)*w) * coefficient)
			}
			return v
		}
		z, p := sum(c.numerator), sum(c.denominator)
		divisor := float64(p.re*p.re) + float64(p.im*p.im)
		re := (float64(z.re*p.re) + float64(z.im*p.im)) / divisor
		im := (float64(z.im*p.re) - float64(p.im*z.re)) / divisor
		return libm.Hypot(re, im), libm.Atan2(im, re)
	}
	point := root{libm.Cos(w), libm.Sin(w)}
	zeros, poles := 1.0, 1.0
	for _, zero := range c.zeros {
		zeros *= point.distance(zero)
		phase += libm.Atan2(point.im-zero.im, point.re-zero.re)
	}
	for _, pole := range c.poles {
		poles *= point.distance(pole)
		phase -= libm.Atan2(point.im-pole.im, point.re-pole.re)
	}
	return zeros / poles, phase
}
