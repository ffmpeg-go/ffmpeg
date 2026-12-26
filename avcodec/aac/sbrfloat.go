// Floating-point calculations for spectral band replication in AAC
// Copyright (c) 2008-2009 Robert Swain ( rob opendot cl )
// Copyright (c) 2009-2010 Alex Converse <alex.converse@gmail.com>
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

// Ported to Go from libavcodec/aacsbr.c and libavcodec/sbrdsp.c in FFmpeg 9.1.

package aac

import (
	"math"
	"slices"
)

// floatReplication implements [replicationMath] for floating-point numbers.
//
// The conversions to float32 stop the compiler from the use of instructions that multiply and add with only one rounding.
// Thus the results are the same on all processors.
type floatReplication struct{}

// split implements [bandMath].
func (floatReplication) split(widths []int, start, stop int) {
	ratio := float32(math.Pow(float64(float32(stop)/float32(start)), float64(1/float32(len(widths)))))
	limit, previous := float32(start), start
	for i := range widths[:len(widths)-1] {
		limit *= ratio
		present := roundToInt(limit)
		widths[i] = present - previous
		previous = present
	}
	widths[len(widths)-1] = stop - previous
}

// roundToInt converts a number to the nearest integer. It selects the even integer if two integers are equally near.
//
// Parameters:
//   - v: the number.
func roundToInt(v float32) int { return int(math.RoundToEven(float64(v))) }

// octaves implements [bandMath].
func (floatReplication) octaves(start, stop, factor int, isAltered bool) int {
	scale := float32(factor)
	if isAltered {
		scale *= 1 / 1.3
	}
	return roundToInt(scale * float32(math.Log2(float64(float32(stop)/float32(start)))))
}

// limiterRatios contains the smallest ratio between the limits of a limiter band for each mode.
var limiterRatios = [3]float32{1.32715174233856803909, 1.18509277094158210129, 1.11987160404675912501}

// isWide implements [bandMath].
func (floatReplication) isWide(start, stop, mode int) bool {
	return float32(stop) >= float32(start)*limiterRatios[mode-1]
}

// power implements [replicationMath].
func (floatReplication) power(exponent int) float32 {
	v := float32(math.Ldexp(1, exponent>>1))
	if exponent&1 != 0 {
		return float32(float64(v) * math.Sqrt2)
	}
	return v
}

// envelopePower implements [replicationMath].
func (f floatReplication) envelopePower(exponent int) float32 {
	if v := f.power(exponent); v <= 1e20 {
		return v
	}
	return 1
}

// divide implements [replicationMath].
func (floatReplication) divide(sum, ratio float32) (first, second float32) {
	first = sum / (1 + ratio)
	return first, first * ratio
}

// chirp implements [replicationMath].
func (floatReplication) chirp(mode uint8, last float32) float32 {
	v := [5]float32{0, 0.75, 0.9, 0.98, 0.6}[mode]
	if v < last {
		v = float32(0.75*v) + float32(0.25*last)
	} else {
		v = float32(0.90625*v) + float32(0.09375*last)
	}
	if v < 0.015625 {
		return 0
	}
	return v
}

// correlation returns the sum of the products of the samples of a band with the samples a number of positions later. The
// function uses conjugate complex numbers.
//
// Parameters:
//   - row: the samples of the band.
//   - lag: the number of positions.
//   - start, end: the range of the samples.
func correlation(row *bandRow[float32], lag, start, end int) (real, imaginary float32) {
	later := row[lag:]
	for i, a := range row[:end] {
		if i >= start {
			b := later[i]
			real += float32(a[0]*b[0]) + float32(a[1]*b[1])
			imaginary += float32(a[0]*b[1]) - float32(a[1]*b[0])
		}
	}
	return real, imaginary
}

// findFilter implements [replicationMath].
func (floatReplication) findFilter(row *bandRow[float32]) (one, two [2]float32) {
	// Each sum has a common part and a different part at one end.
	const end = maxColumns
	add := func(real, imaginary float32, lag, i int) (float32, float32) {
		a, b := row[i], row[i+lag]
		return real + float32(a[0]*b[0]) + float32(a[1]*b[1]), imaginary + float32(a[0]*b[1]) - float32(a[1]*b[0])
	}
	commonEnergy, _ := correlation(row, 0, 1, end)
	energyLast, _ := add(commonEnergy, 0, 0, 0)
	energyNear, _ := add(commonEnergy, 0, 0, end)
	commonRe, commonIm := correlation(row, 1, 1, end)
	re, im := add(commonRe, commonIm, 1, 0)           // The correlation of the two samples before the present one.
	nearRe, nearIm := add(commonRe, commonIm, 1, end) // The correlation of the present sample and the one before it.
	farRe, farIm := correlation(row, 2, 0, end)

	square := float32(re*re) + float32(im*im)
	if d := float32(energyLast*energyNear) - float32(square/1.000001); d != 0 {
		two[0] = (float32(nearRe*re) - float32(nearIm*im) - float32(farRe*energyNear)) / d
		two[1] = (float32(nearRe*im) + float32(nearIm*re) - float32(farIm*energyNear)) / d
	}
	if energyNear != 0 {
		one[0] = -(nearRe + float32(two[0]*re) + float32(two[1]*im)) / energyNear
		one[1] = -(nearIm + float32(two[1]*re) - float32(two[0]*im)) / energyNear
	}
	if float32(two[0]*two[0])+float32(two[1]*two[1]) >= 16 || float32(one[0]*one[0])+float32(one[1]*one[1]) >= 16 {
		return [2]float32{}, [2]float32{}
	}
	return one, two
}

// generate implements [replicationMath].
func (floatReplication) generate(high, low *bandRow[float32], one, two [2]float32, chirp float32, start, end int) {
	a, b := float32(two[0]*chirp)*chirp, float32(two[1]*chirp)*chirp
	c, d := one[0]*chirp, one[1]*chirp
	generateFloat.Best(high[start:end], low[start-2:end], [4]float32{a, b, c, d})
}

// energy implements [replicationMath].
func (floatReplication) energy(rows []bandRow[float32], start, end int, isGroup bool) float32 {
	var sum float32
	for i := range rows {
		var re, im float32
		for _, v := range rows[i][start:end] {
			re += float32(v[0] * v[0])
			im += float32(v[1] * v[1])
		}
		sum += re + im
	}
	if isGroup {
		return sum / float32((end-start)*len(rows))
	}
	return sum * (0.5 / float32((end-start)/2))
}

// findGains implements [replicationMath].
func (floatReplication) findGains(t *gainTables[float32], envelope, start, end int, sines *[maxReplicated]bool, isAttack bool, limit int) {
	const (
		smallest = 0x1p-126 // The smallest normal number.
		epsilon  = 0x1p-23
	)
	limits := [4]float32{0.70795, 1, 1.41254, 1e10}
	target, noise, current := t.target[envelope][start:end], t.noise[envelope][start:end], t.current[envelope][start:end]
	gains, added, sine := t.gains[envelope][start:end], t.added[envelope][start:end], t.sines[envelope][start:end]
	hasGroup := t.hasGroup[envelope][start:end]

	var wanted, present float32
	for i := range gains {
		part := target[i] / (1 + noise[i])
		added[i] = squareRoot(part * noise[i])
		sine[i] = 0
		if sines[start+i] {
			sine[i] = squareRoot(part)
		}
		var gain float32
		switch {
		case hasGroup[i]:
			gain = target[i] * noise[i] / ((1 + current[i]) * (1 + noise[i]))
		case isAttack:
			gain = target[i] / (1 + current[i])
		default:
			gain = target[i] / ((1 + current[i]) * (1 + noise[i]))
		}
		gains[i] = squareRoot(gain) + smallest
		wanted += target[i]
		present += current[i]
	}
	largest := minimum(1e5, limits[limit]*squareRoot((epsilon+wanted)/(epsilon+present)))

	present = 0
	for i := range gains {
		added[i] = minimum(added[i], added[i]*largest/gains[i])
		gains[i] = minimum(gains[i], largest)
		energy := float32(float32(current[i]*gains[i])*gains[i]) + float32(sine[i]*sine[i])
		if !isAttack && sine[i] == 0 {
			energy += float32(added[i] * added[i])
		}
		present += energy
	}
	// The limit makes the energy smaller. This factor compensates for that.
	boost := minimum(1.584893192, squareRoot((epsilon+wanted)/(epsilon+present)))
	for i := range gains {
		gains[i] *= boost
		added[i] *= boost
		sine[i] *= boost
	}
}

// smoothFactors contains the weights of the present gain and the four gains before it.
var smoothFactors = [5]float32{0.33333333333333, 0.30150283239582, 0.21816949906249, 0.11516383427084, 0.03183050093751}

// smooth implements [replicationMath].
func (floatReplication) smooth(dst []float32, history [][maxReplicated]float32) {
	last := len(history) - 1
	for i := range dst {
		var sum float32
		for j, factor := range smoothFactors {
			sum += float32(history[last-j][i] * factor)
		}
		dst[i] = sum
	}
}

// scale implements [replicationMath].
func (floatReplication) scale(dst [][2]float32, rows []bandRow[float32], column int, gains []float32) {
	for i, gain := range gains {
		v := rows[i][column]
		dst[i] = [2]float32{v[0] * gain, v[1] * gain}
	}
}

// addNoise implements [replicationMath].
func (floatReplication) addNoise(dst [][2]float32, sines, noise []float32, index int, phase [2]float32) {
	first := (index + 1) % len(replicationNoise)
	noiseFloat.Best(dst, sines, noise, repeatedNoise[first:][:len(dst)], phase)
}

// repeatedNoise contains replicationNoise and then its first values again.
var repeatedNoise = append(slices.Clone(replicationNoise[:]), replicationNoise[:maxReplicated]...)

// addSines implements [replicationMath].
func (floatReplication) addSines(dst [][2]float32, sines []float32, phase [2]float32) bool {
	part := 0
	if phase[0] == 0 {
		part = 1
	}
	sign := phase[part]
	for i := range dst {
		dst[i][part] += float32(sines[i] * sign)
		if part == 1 {
			sign = -sign
		}
	}
	return true
}
