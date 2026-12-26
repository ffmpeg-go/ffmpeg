// Fixed-point calculations for spectral band replication in AAC
// Copyright (c) 2008-2009 Robert Swain ( rob opendot cl )
// Copyright (c) 2009-2010 Alex Converse <alex.converse@gmail.com>
// Copyright (c) 2013 MIPS Technologies, Inc., California.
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

// Ported to Go from libavcodec/aacsbr_fixed.c and libavcodec/sbrdsp_fixed.c in FFmpeg 9.1.

package aac

import (
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/internal/softfloat"
)

// fixedReplication implements [replicationMath] for fixed-point numbers.
type fixedReplication struct{}

// bandBits is the number of bits after the point in the numbers for the limits of the bands.
const bandBits = 23

// fixedLog returns ln(1+x) with 31 bits after the point.
//
// Parameters:
//   - x: the number. It has 31 bits after the point.
func fixedLog(x int32) int32 {
	sum, power := x, x
	for i := range 10 {
		power = product(power, x, 31)
		part := product(power, int32((1<<31+int64(i+2)/2)/int64(i+2)), 31)
		if i%2 == 0 {
			part = -part
		}
		sum += part
	}
	return sum
}

// fixedExp returns e^x with 23 bits after the point.
//
// Parameters:
//   - x: the number. It has 23 bits after the point.
func fixedExp(x int32) int32 {
	sum, power, factorial := 1<<bandBits+x, x, int64(1)
	for i := range int64(7) {
		factorial *= i + 2
		power = product(power, x, bandBits)
		sum += product(power, int32((1<<31+factorial/2)/factorial), 31)
	}
	return sum
}

// ratioLog returns the logarithm of the ratio between two bands.
//
// Parameters:
//   - start, stop: the bands.
//
// The result consists of ln(ratio/2^n) with 31 bits after the point, and n.
func ratioLog(start, stop int) (fraction, n int32) {
	ratio := int32((stop << bandBits) / start)
	shift := bits.LeadingZeros32(uint32(ratio)) - 1
	return fixedLog(int32(uint32(ratio)<<shift - 1<<31)), int32(8 - shift)
}

// split implements [bandMath].
func (fixedReplication) split(widths []int, start, stop int) {
	const ln2 = 5814540 // It has 23 bits after the point.
	fraction, n := ratioLog(start, stop)
	ratio := fixedExp(((fraction+0x80)>>8 + n*ln2) / int32(len(widths)))
	limit, previous := int32(start)<<bandBits, start
	for i := range widths[:len(widths)-1] {
		limit = product(limit, ratio, bandBits)
		present := int((limit + 1<<(bandBits-1)) >> bandBits)
		widths[i] = present - previous
		previous = present
	}
	widths[len(widths)-1] = stop - previous
}

// octaves implements [bandMath].
func (fixedReplication) octaves(start, stop, factor int, isAltered bool) int {
	const (
		halfByLn2 = 1549082005 // 0.5/ln(2) with 31 bits after the point.
		altered   = 1651910528 // 1/1.3
	)
	fraction, n := ratioLog(start, stop)
	fraction = product(fraction, halfByLn2, 30)
	octaves := ((fraction+0x80)>>8 + n<<bandBits) * int32(factor)
	if isAltered {
		octaves = product(octaves, altered, 31)
	}
	return int((octaves + 1<<(bandBits-1)) >> bandBits)
}

// isWide implements [bandMath].
func (fixedReplication) isWide(start, stop, mode int) bool {
	ratio := fromFloat[int32](limiterRatios[mode-1], bandBits)
	return int32(stop<<bandBits) >= int32(start)*ratio
}

// power implements [replicationMath].
func (fixedReplication) power(exponent int) softfloat.Number {
	v := softfloat.Number{Mantissa: 1 << 29, Exponent: int32(exponent>>1 + 1)}
	if exponent&1 != 0 {
		v.Mantissa = 759250125 // sqrt(2)
	}
	return v
}

// envelopePower implements [replicationMath].
func (f fixedReplication) envelopePower(exponent int) softfloat.Number {
	if v := f.power(exponent); v.Exponent <= 66 {
		return v
	}
	return softfloat.One
}

// divide implements [replicationMath].
func (fixedReplication) divide(sum, ratio softfloat.Number) (first, second softfloat.Number) {
	first = sum.Div(softfloat.One.Add(ratio))
	return first, first.Mul(ratio)
}

// chirp implements [replicationMath].
func (fixedReplication) chirp(mode uint8, last int32) int32 {
	v := [5]int32{0, 1610612736, 1932735283, 2104533975, 1288490189}[mode]
	factor, lastFactor := int64(1946157056), int64(201326592)
	if v < last {
		factor, lastFactor = 1610612736, 0x20000000
	}
	v = int32((int64(v)*factor + int64(last)*lastFactor + 0x40000000) >> 31)
	if v < 0x2000000 {
		return 0
	}
	return v
}

// complexSum is a sum of products of complex numbers.
type complexSum struct{ real, imaginary int64 }

// add adds the products of some samples of a band with the samples a number of positions later. It uses conjugate complex
// numbers.
//
// Parameters:
//   - row: the samples of the band.
//   - lag: the number of positions.
//   - start, end: the range of the samples.
func (s complexSum) add(row *bandRow[int32], lag, start, end int) complexSum {
	for i := start; i < end; i++ {
		a, b := row[i], row[i+lag]
		s.real += int64(a[0])*int64(b[0]) + int64(a[1])*int64(b[1])
		s.imaginary += int64(a[0])*int64(b[1]) - int64(a[1])*int64(b[0])
	}
	return s
}

// numbers converts the sum.
func (s complexSum) numbers() (real, imaginary softfloat.Number) {
	return roundSum(s.real), roundSum(s.imaginary)
}

// roundSum converts a sum and keeps only its 24 most important bits.
//
// Parameters:
//   - sum: the sum.
func roundSum(sum int64) softfloat.Number {
	shift := 1
	if high := int32(sum >> 32); high != 0 {
		shift = 32
		for max(high, -high) < 0x40000000 {
			high *= 2
			shift--
		}
	}
	mantissa := int32((sum + int64(uint32(1)<<(shift-1))) >> shift)
	mantissa = int32((int64(mantissa)+0x40)>>7) * 64
	return softfloat.FromFixed(mantissa, 15-shift)
}

// filterCoefficient converts a coefficient to a fixed-point number with 29 bits after the point.
//
// Parameters:
//   - v: the coefficient.
func filterCoefficient(v softfloat.Number) int32 {
	switch shift := 1 - v.Exponent; {
	case shift <= -2:
		return math.MaxInt32
	case shift >= 31:
		return 0
	case shift <= 0:
		return v.Mantissa << -shift
	default:
		return (v.Mantissa + 1<<(shift-1)) >> shift
	}
}

// isUnstable tells if the absolute value of a coefficient is 4 or more.
//
// Parameters:
//   - v: the coefficient.
func isUnstable(v [2]int32) bool {
	a, b := int64(v[0]>>1), int64(v[1]>>1)
	return (a*a+b*b+0x40000000)>>31 >= 0x20000000
}

// findFilter implements [replicationMath].
func (fixedReplication) findFilter(row *bandRow[int32]) (one, two [2]int32) {
	// Each sum has a common part and a different part at one end.
	const end = maxColumns
	common := complexSum{}.add(row, 0, 1, end)
	energyLast := roundSum(common.add(row, 0, 0, 1).real)
	energyNear := roundSum(common.add(row, 0, end, end+1).real)
	common = complexSum{}.add(row, 1, 1, end)
	re, im := common.add(row, 1, 0, 1).numbers()               // The correlation of the two samples before the present one.
	nearRe, nearIm := common.add(row, 1, end, end+1).numbers() // The correlation of the present sample and the one before it.
	farRe, farIm := complexSum{}.add(row, 2, 0, end).numbers()

	square := re.Mul(re).Add(im.Mul(im)).Mul(softfloat.Number{Mantissa: 0x3FFFFBCE}) // 0.999999
	twoRe, twoIm := softfloat.Zero, softfloat.Zero
	if d := energyLast.Mul(energyNear).Sub(square); d.Mantissa != 0 {
		twoRe = nearRe.Mul(re).Sub(nearIm.Mul(im)).Sub(farRe.Mul(energyNear)).Div(d)
		twoIm = nearRe.Mul(im).Add(nearIm.Mul(re)).Sub(farIm.Mul(energyNear)).Div(d)
	}
	oneRe, oneIm := softfloat.Zero, softfloat.Zero
	if energyNear.Mantissa != 0 {
		oneRe = nearRe.Add(twoRe.Mul(re).Add(twoIm.Mul(im)))
		oneIm = nearIm.Add(twoIm.Mul(re).Sub(twoRe.Mul(im)))
		oneRe.Mantissa, oneIm.Mantissa = -oneRe.Mantissa, -oneIm.Mantissa
		oneRe, oneIm = oneRe.Div(energyNear), oneIm.Div(energyNear)
	}
	one = [2]int32{filterCoefficient(oneRe), filterCoefficient(oneIm)}
	two = [2]int32{filterCoefficient(twoRe), filterCoefficient(twoIm)}
	if isUnstable(two) || isUnstable(one) {
		return [2]int32{}, [2]int32{}
	}
	return one, two
}

// generate implements [replicationMath].
func (fixedReplication) generate(high, low *bandRow[int32], one, two [2]int32, chirp int32, start, end int) {
	c, d := int64(product(one[0], chirp, 31)), int64(product(one[1], chirp, 31))
	chirp = product(chirp, chirp, 31)
	a, b := int64(product(two[0], chirp, 31)), int64(product(two[1], chirp, 31))
	src, dst := low[start-2:end], high[start:end]
	for i := range dst {
		x, y, z := src[i], src[i+1], src[i+2]
		x0, x1, y0, y1 := int64(x[0]), int64(x[1]), int64(y[0]), int64(y[1])
		dst[i] = [2]int32{
			int32((int64(z[0])<<29 + x0*a - x1*b + y0*c - y1*d + 1<<28) >> 29),
			int32((int64(z[1])<<29 + x1*a + x0*b + y1*c + y0*d + 1<<28) >> 29),
		}
	}
}

// sumSquares returns the sum of the squares of the samples.
//
// Parameters:
//   - samples: the samples. Their number must be even.
func sumSquares(samples [][2]int32) softfloat.Number {
	var sum uint64
	var parts [4]uint64
	shift := 0 // The number of bits that the sum does not contain.
	square := func(v int32) uint64 { return uint64(int64(v) * int64(v)) }
	for i := 0; i < len(samples); i += 2 {
		a, b := samples[i], samples[i+1]
		parts[0] += square(a[0])
		parts[1] += square(a[1])
		parts[2] += square(b[0])
		parts[3] += square(b[1])
		if parts[0]|parts[1]|parts[2]|parts[3] <= math.MaxUint64-1<<62 && i+2 < len(samples) {
			continue
		}
		for j := range parts {
			parts[j] >>= shift
		}
		for parts[0]|parts[1]|parts[2]|parts[3] > (math.MaxUint64-sum)>>2 {
			for j := range parts {
				parts[j] >>= 1
			}
			sum >>= 1
			shift++
		}
		sum += parts[0] + parts[1] + parts[2] + parts[3]
		parts = [4]uint64{}
	}
	drop := 1
	if high := uint32(sum >> 32); high != 0 {
		drop = 33 - bits.LeadingZeros32(high)
	}
	return softfloat.FromFixed(int32(uint32((sum+1<<(drop-1))>>drop)>>1), 15-shift-drop)
}

// energy implements [replicationMath].
func (fixedReplication) energy(rows []bandRow[int32], start, end int, isGroup bool) softfloat.Number {
	if !isGroup {
		return sumSquares(rows[0][start:end]).Mul(softfloat.FromFixed(0x20000000/int32((end-start)/2), 30))
	}
	sum := softfloat.Zero
	for i := range rows {
		sum = sum.Add(sumSquares(rows[i][start:end]))
	}
	return sum.Mul(softfloat.FromFixed(0x20000000/int32((end-start)*len(rows)), 29))
}

// smaller returns the smaller one of two numbers.
//
// Parameters:
//   - a, b: the numbers.
func smaller(a, b softfloat.Number) softfloat.Number {
	if a.Greater(b) {
		return b
	}
	return a
}

// fixedLimits contains the largest gains.
var fixedLimits = [4]softfloat.Number{
	{Mantissa: 760155524, Exponent: 0}, {Mantissa: 0x20000000, Exponent: 1},
	{Mantissa: 758351638, Exponent: 1}, {Mantissa: 625000000, Exponent: 34},
}

// findGains implements [replicationMath]. Refer to the comments in the function for floating-point numbers.
func (fixedReplication) findGains(t *gainTables[softfloat.Number], envelope, start, end int, sines *[maxReplicated]bool, isAttack bool, limit int) {
	var (
		one      = softfloat.One
		smallest = softfloat.Number{Mantissa: 0x20000000, Exponent: -149}
		epsilon  = softfloat.Number{Mantissa: 0x29F16B12, Exponent: -16}
	)
	target, noise, current := t.target[envelope][start:end], t.noise[envelope][start:end], t.current[envelope][start:end]
	gains, added, sine := t.gains[envelope][start:end], t.added[envelope][start:end], t.sines[envelope][start:end]
	hasGroup := t.hasGroup[envelope][start:end]

	wanted, present := softfloat.Zero, softfloat.Zero
	for i := range gains {
		part := target[i].Div(one.Add(noise[i]))
		added[i] = part.Mul(noise[i]).Sqrt()
		sine[i] = softfloat.Zero
		if sines[start+i] {
			sine[i] = part.Mul(one).Sqrt()
		}
		var gain softfloat.Number
		switch {
		case hasGroup[i]:
			gain = target[i].Mul(noise[i]).Div(one.Add(current[i]).Mul(one.Add(noise[i])))
		case isAttack:
			gain = target[i].Div(one.Add(current[i]))
		default:
			gain = target[i].Div(one.Add(current[i]).Mul(one.Add(noise[i])))
		}
		gains[i] = gain.Sqrt().Add(smallest)
		wanted = wanted.Add(target[i])
		present = present.Add(current[i])
	}
	wanted = epsilon.Add(wanted)
	largest := fixedLimits[limit].Mul(wanted.Div(epsilon.Add(present)).Sqrt())
	largest = smaller(largest, softfloat.Number{Mantissa: 0x30D40000, Exponent: 17}) // 100000

	present = softfloat.Zero
	for i := range gains {
		added[i] = smaller(added[i], added[i].Mul(largest).Div(gains[i]))
		gains[i] = smaller(gains[i], largest)
		present = present.Add(current[i].Mul(gains[i]).Mul(gains[i]))
		present = present.Add(sine[i].Mul(sine[i]))
		if !isAttack && sine[i].Mantissa == 0 {
			present = present.Add(added[i].Mul(added[i]))
		}
	}
	boost := smaller(wanted.Div(epsilon.Add(present)).Sqrt(), softfloat.Number{Mantissa: 0x32B771ED, Exponent: 1}) // 1.585
	for i := range gains {
		gains[i], added[i], sine[i] = gains[i].Mul(boost), added[i].Mul(boost), sine[i].Mul(boost)
	}
}

// fixedSmoothFactors contains the weights of the present gain and the four gains before it.
var fixedSmoothFactors = [5]softfloat.Number{
	{Mantissa: 715827883, Exponent: -1}, {Mantissa: 647472402, Exponent: -1}, {Mantissa: 937030863, Exponent: -2},
	{Mantissa: 989249804, Exponent: -3}, {Mantissa: 546843842, Exponent: -4},
}

// smooth implements [replicationMath].
func (fixedReplication) smooth(dst []softfloat.Number, history [][maxReplicated]softfloat.Number) {
	last := len(history) - 1
	for i := range dst {
		// As in FFmpeg, the exponent of the first number is 0. Thus the sum of small numbers is less accurate.
		var sum softfloat.Number
		for j, factor := range fixedSmoothFactors {
			sum = sum.Add(history[last-j][i].Mul(factor))
		}
		dst[i] = sum
	}
}

// sampleShift is the shift that converts the mantissa of a gain with the exponent 0 to a sample.
const sampleShift = 22

// scale implements [replicationMath].
func (fixedReplication) scale(dst [][2]int32, rows []bandRow[int32], column int, gains []softfloat.Number) {
	for i, gain := range gains {
		shift := sampleShift - gain.Exponent
		if shift >= 61 {
			continue
		}
		v, factor := rows[i][column], int64((gain.Mantissa+0x40)>>7)
		round := int64(1) << (shift & 63)
		for j := range v {
			dst[i][j] = int32((int64(v[j])*factor + round) >> ((shift + 1) & 63))
		}
	}
}

// roundedShift returns v/2^shift.
//
// Parameters:
//   - v: the number.
//   - shift: the number of bits. It must not be 0.
func roundedShift(v, shift int32) int32 { return (v + 1<<(shift-1)) >> shift }

// addNoise implements [replicationMath].
func (fixedReplication) addNoise(dst [][2]int32, sines, noise []softfloat.Number, index int, phase [2]int32) {
	for i := range dst {
		index = (index + 1) % len(replicationNoise)
		isSine := sines[i].Mantissa != 0
		factor := noise[i]
		if isSine {
			factor = sines[i]
		}
		shift := sampleShift - factor.Exponent
		if shift < 1 { // The gain is too large.
			return
		}
		if shift < 30 {
			for j := range dst[i] {
				v := factor.Mantissa * phase[j]
				if !isSine {
					v = product(factor.Mantissa, fixedNoise[index][j], 31)
				}
				dst[i][j] += roundedShift(v, shift)
			}
		}
		phase[1] = -phase[1]
	}
}

// fixedNoise contains the values of replicationNoise with 31 bits after the point.
var fixedNoise = func() (table [len(replicationNoise)][2]int32) {
	for i, v := range replicationNoise {
		table[i] = [2]int32{fromFloat[int32](v[0], 31), fromFloat[int32](v[1], 31)}
	}
	return table
}()

// addSines implements [replicationMath].
func (fixedReplication) addSines(dst [][2]int32, sines []softfloat.Number, phase [2]int32) bool {
	part := 0
	if phase[0] == 0 {
		part = 1
	}
	sign := phase[part]
	for i := range dst {
		shift := sampleShift - sines[i].Exponent
		// FFmpeg examines two bands before it changes them.
		if shift < 1 || i%2 == 0 && i+1 < len(dst) && sampleShift-sines[i+1].Exponent < 1 {
			return false
		}
		if shift < 32 {
			dst[i][part] += roundedShift(sines[i].Mantissa*sign, shift)
		}
		if part == 1 {
			sign = -sign
		}
	}
	return true
}
