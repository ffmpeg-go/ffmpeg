// G.729, G.729 Annex D postfilter
// Copyright (c) 2008 Vladimir Voroshilov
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

// Ported to Go from libavcodec/g729postfilter.c in FFmpeg 9.1.

package g729

import "github.com/avsuite-go/ffmpeg/internal/celp"

const (
	pastResidual = longestLag + 9 // The number of samples before the subframe that the pitch filter uses.
	steps        = 8              // The number of positions between two samples for the lag of the pitch filter.
)

// postfilter is the filter that makes the noise of the codec less clear.
type postfilter struct {
	speech   [order]int16                   // The last samples before the filter.
	residual [pastResidual + subframe]int16 // The signal without the shape of the voice.
	result   [order]int16                   // The last samples before the last step.
	tilt     int16                          // The last sample before the last step.
	volume   int16                          // The present change of the volume. (1.14)
}

// apply filters a subframe. It returns true if the voice has a clear pitch.
//
// Parameters:
//   - speech: space for order samples, and then the subframe.
//   - lpc: the coefficients of the filter for the voice.
//   - lag: the lag of the first subframe.
func (p *postfilter) apply(speech *[order + subframe]int16, lpc *[order]int16, lag int) bool {
	samples := speech[order:]
	before := loudness(samples)

	var zeros, poles [order]int16
	for i, v := range lpc {
		zeros[i] = int16((int32(v)*int32(zeroFactors[i]) + 0x4000) >> 15)
		poles[i] = int16((int32(v)*int32(poleFactors[i]) + 0x4000) >> 15)
	}
	copy(speech[:], p.speech[:])
	copy(p.speech[:], speech[subframe:])
	for i := range samples {
		sum := int32(0x800)
		for k, f := range &zeros {
			sum += int32(f) * int32(speech[order+i-1-k])
		}
		p.residual[pastResidual+i] = int16(int32(samples[i]) + sum>>12)
	}

	var filtered [subframe + 1]int16
	isPeriodic := p.emphasizePitch(&filtered, lag)
	copy(p.residual[:pastResidual], p.residual[subframe:])

	reflection := compensate(filtered[:subframe], &zeros, &poles)
	var result [order + subframe]int16
	copy(result[:], p.result[:])
	celp.SynthesizeInt16(result[:], filtered[:subframe], poles[:], celp.Rounding{Add: 0x800})
	copy(p.result[:], result[subframe:])
	p.correctTilt(samples, result[order:], reflection)

	p.restoreVolume(samples, before, loudness(samples))
	return isPeriodic
}

// loudness returns the sum of the sizes of all samples.
//
// Parameters:
//   - samples: the samples.
func loudness(samples []int16) (sum int32) {
	for _, v := range samples {
		sum += max(int32(v), -int32(v))
	}
	return sum
}

// delayed is a signal from the past that is similar to the subframe.
type delayed struct {
	lag                   int
	step                  int // The fraction of the lag, or zero.
	samples               []int16
	product, energy       int16 // The correlation with the subframe, and the energy of the signal.
	productBits, sizeBits int   // The number of bits that these numbers lost.
}

// emphasizePitch adds a signal from the past to the subframe, to make its pitch clearer. If there is no similar signal, it only
// copies the subframe and returns false.
//
// Parameters:
//   - dst: the result. The function uses the last sample for other data.
//   - lag: the approximate lag.
func (p *postfilter) emphasizePitch(dst *[subframe + 1]int16, lag int) bool {
	// The scale of the signal uses the range of the numbers.
	all := int32(0)
	for _, v := range &p.residual {
		all |= max(int32(v), -int32(v))
	}
	shift := 3
	if all != 0 {
		shift = celp.Log2(all) - 11
	}
	left, right := max(-shift, 0), max(shift, 0)
	var scaled [pastResidual + subframe]int16
	for i, v := range &p.residual {
		scaled[i] = v << left >> right
	}

	var signals [steps - 1][subframe + 1]int16
	present := p.residual[pastResidual:]
	best := findDelayed(&scaled, &signals, lag)
	if best.product == 0 {
		copy(dst[:], present)
		return false
	}
	if best.step != 0 {
		long := delayed{samples: dst[:subframe]}
		interpolate(dst[:], scaled[:], pastResidual-best.lag, longFilter[:], steps, steps-best.step)
		long.measure(scaled[pastResidual:])
		if long.isBetter(&best) {
			best = long
		}
		for i, v := range best.samples {
			best.samples[i] = v << right >> left
		}
	} else {
		best.samples = p.residual[pastResidual-best.lag:][:subframe]
	}

	product, energy := int64(best.product)<<best.productBits>>1, int64(best.energy)<<best.sizeBits
	weight := int32(max(energy<<15/(energy+product), 21845))
	celp.MixInt16(dst[:subframe], present, best.samples, int16(weight), int16(1<<15-weight), 1<<14, 15)
	return true
}

// measure compares the signal with the subframe.
//
// Parameters:
//   - present: the subframe.
func (d *delayed) measure(present []int16) {
	if product := dot(d.samples, present); product >= 0 {
		d.productBits = max(celp.Log2(product)-14, 0)
		d.product = int16(product >> d.productBits)
	}
	energy := dot(d.samples, d.samples)
	d.sizeBits = max(celp.Log2(energy)-14, 0)
	d.energy = int16(energy >> d.sizeBits)
}

// isBetter tells if the signal is more similar to the subframe than a different one.
//
// Parameters:
//   - other: the other signal.
func (d *delayed) isBetter(other *delayed) bool {
	a := quality(int32(other.product)*int32(other.product), d.energy)
	b := quality(int32(d.product)*int32(d.product), other.energy)
	if shift := 2*(d.productBits-other.productBits) - (d.sizeBits - other.sizeBits); shift > 0 {
		a >>= shift
	} else {
		b >>= min(-shift, 31)
	}
	return b > a
}

// quality returns a product, divided by 32768. The comparison of two such products replaces the comparison of two quotients.
//
// Parameters:
//   - square: the square of the correlation of one signal.
//   - energy: the energy of the other signal.
func quality(square int32, energy int16) int32 { return int32(int64(square) * int64(energy) >> 15) }

// findDelayed finds the best signal from the past. The field product of the result is zero if there is none.
//
// Parameters:
//   - scaled: the signal.
//   - signals: the memory for the signals between two samples.
//   - lag: the approximate lag.
func findDelayed(scaled *[pastResidual + subframe]int16, signals *[steps - 1][subframe + 1]int16, lag int) (best delayed) {
	present := scaled[pastResidual:]
	energy := dot(present, present)
	if energy == 0 {
		return best
	}
	energyBits := max(celp.Log2(energy)-14, 0)
	energy >>= energyBits

	product := int32(0)
	for i := lag - 1; i <= lag+1; i++ {
		if v := dot(present, scaled[pastResidual-i:]); v > product {
			product, best.lag = v, i
		}
	}
	if product == 0 {
		return best
	}

	// Each signal has one sample more than the subframe. It is thus for two lags that have a difference of one sample.
	source := scaled[pastResidual-best.lag:][:subframe]
	size := dot(source, source)
	var sizes [steps - 1][2]int32
	largest := size
	for k := range signals {
		s := signals[k][:]
		interpolate(s, scaled[:], pastResidual-best.lag, shortFilter[:], steps, steps-1-k)
		middle := dot(s[1:subframe], s[1:])
		sizes[k] = [2]int32{middle + int32(s[0])*int32(s[0]), middle + int32(s[subframe])*int32(s[subframe])}
		largest = max(largest, sizes[k][0], sizes[k][1])
	}
	if best.sizeBits = celp.Log2(largest) - 14; best.sizeBits < 0 {
		return best
	}
	best.productBits = max(best.sizeBits, energyBits)
	best.energy, best.product = int16(size>>best.sizeBits), int16(product>>best.productBits)
	square, offset := int32(best.product)*int32(best.product), 1
	for k := range signals {
		for i, size := range sizes[k] {
			product := int16(max(dot(signals[k][i:i+subframe], present)>>best.productBits, 0))
			energy := int16(size >> best.sizeBits)
			if s := int32(product) * int32(product); quality(s, best.energy) > quality(square, energy) {
				square, best.product, best.energy = s, product, energy
				best.step, offset = k+1, i
			}
		}
	}
	if best.step != 0 {
		best.samples = signals[best.step-1][offset : offset+subframe]
		best.lag -= offset
	}
	if int64(square)<<(2*best.productBits+1) < int64(best.energy)*int64(energy)<<(best.sizeBits+energyBits) {
		best.product = 0
	}
	return best
}

// compensate measures the filter for the shape of the voice. It makes the subframe less loud if the filter makes it louder, and
// returns the reflection coefficient for [postfilter.correctTilt]. (3.12)
//
// Parameters:
//   - samples: the subframe.
//   - zeros, poles: the filter.
func compensate(samples []int16, zeros, poles *[order]int16) int32 {
	const size = 20
	var response [order + 1 + 22]int16 // It is the response of the filter to one pulse, after the first zeros.
	response[order] = 1 << 12
	copy(response[order+1:], zeros[:])
	celp.SynthesizeInt16(response[1:], response[order+1:], poles[:], celp.Rounding{Add: 0x800})

	r := response[order:]
	energy, product := dot(r[:size], r), dot(r[:size], r[1:])
	if shift := celp.Log2(energy) - 14; shift > 0 {
		energy >>= shift
		product >>= shift
	}
	if max(product, -product) > energy || energy == 0 {
		return 0
	}
	if gain := loudness(r[:size]) >> 2; gain > 1<<10 {
		factor := 1 << 25 / gain
		for i, v := range samples {
			samples[i] = int16((int32(v)*factor + 0x4000) >> 15)
		}
	}
	return int32(int16(-(product << 15) / energy))
}

// correctTilt makes the high frequencies louder or less loud, as they were before the filter.
//
// Parameters:
//   - dst: the result.
//   - src: the subframe.
//   - reflection: the reflection coefficient of the filter.
func (p *postfilter) correctTilt(dst, src []int16, reflection int32) {
	factor, half, shift := int32(29491), int32(1<<10), 11
	if reflection > 0 {
		factor, half, shift = 6554, 1<<13, 14
	}
	tilt := (reflection*factor + 0x4000) >> 15
	gain := half << 16 / int32(celp.ClipInt16(1<<15-max(tilt, -tilt)))
	tilt >>= 1
	last := int32(p.tilt)
	for i, v := range src {
		t := int32(v) + (tilt*last*2+0x4000)>>15
		dst[i] = int16((t*gain + half) >> shift)
		last = int32(v)
	}
	p.tilt = int16(last)
}

// restoreVolume changes the volume slowly to that before the filter.
//
// Parameters:
//   - samples: the subframe.
//   - before, after: the loudness before the filter and after it.
func (p *postfilter) restoreVolume(samples []int16, before, after int32) {
	if after == 0 && before != 0 {
		p.volume = 0
		return
	}
	const part = 1<<15 - 32358 // Each sample moves the volume by this part of the difference.
	gain := int32(0)
	if before != 0 {
		a, b := 14-celp.Log2(before), 14-celp.Log2(after)
		before, after = scale(before, a), scale(after, b)
		ratio := int32(0)
		if before < after {
			ratio = scale(before<<15/after, b-a-1)
		} else {
			ratio = scale((before-after)<<14/after+0x4000, b-a)
		}
		gain = int32((min(uint32(ratio), 32767)*part + 0x4000) >> 15)
	}
	for i, v := range samples {
		p.volume = celp.ClipInt16(gain + (int32(p.volume)*(1<<15-part)+0x4000)>>15)
		samples[i] = celp.ClipInt16((int32(v)*int32(p.volume) + 0x2000) >> 14)
	}
}

// scale multiplies a number by a power of two.
//
// Parameters:
//   - v: the number. It is not negative.
//   - bits: the exponent.
func scale(v int32, bits int) int32 {
	if bits < 0 {
		return int32(uint32(v) >> -bits)
	}
	return v << bits
}
