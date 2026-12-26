// Pulses of a CELT band
// Copyright (c) 2007-2008 CSIRO
// Copyright (c) 2007-2009 Xiph.Org Foundation
// Copyright (c) 2008-2009 Gregory Maxwell
// Copyright (c) 2012 Andrew D'Addesio
// Copyright (c) 2013-2014 Mozilla Corporation
// Copyright (c) 2017 Rostislav Pehlivanov <atomnuker@gmail.com>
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

// Ported to Go from libavcodec/opus/pvq.c in FFmpeg 9.1.

package opus

import (
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// vectorCounts contains the number of vectors with a number of dimensions and of pulses, of which the first number is not
// negative. The table is symmetrical. The first index is the smaller one of the two numbers.
var vectorCounts = func() (counts [15][178]uint32) {
	counts[0][0] = 1
	for n := 1; n < len(counts); n++ {
		for k := n; k < len(counts[n]); k++ {
			// The large numbers do not fit in 32 bits. The streams do not use them.
			counts[n][k] = countOf(&counts, n-1, k) + countOf(&counts, n, k-1) + countOf(&counts, n-1, k-1)
		}
	}
	return counts
}()

// countOf returns a number from [vectorCounts].
//
// Parameters:
//   - counts: the table.
//   - n, k: the number of dimensions and the number of pulses.
func countOf(counts *[15][178]uint32, n, k int) uint32 { return counts[min(n, k)][max(n, k)] }

// part is a band or a part of a band.
type part struct {
	band   int
	level  int // The number of divisions of the band.
	bits   int // The available bits, in units of 1/8.
	blocks int // The number of short blocks in the part.
	size   int // The logarithm of the number of samples in relation to the smallest frame. It is -1 for the half of it.
	gain   float32
	fill   uint32 // One bit for each block that can get random numbers or a copy of another band.
	shift  int    // The distance between the blocks of the two halves in a mask.
}

// roundedProduct returns the product of two numbers with 15 bits after the point.
//
// Parameters:
//   - a, b: the numbers.
func roundedProduct(a, b int) int { return (a*b + 1<<14) >> 15 }

// cosine returns an approximation of a cosine with 15 bits after the point.
//
// Parameters:
//   - x: the angle. A right angle is 16384.
func cosine(x int) int {
	x = (x*x + 4096) >> 13
	return 32767 - x + roundedProduct(x, -7651+roundedProduct(x, 8277+roundedProduct(-626, x))) + 1
}

// logTangent returns the binary logarithm of a tangent with 11 bits after the point.
//
// Parameters:
//   - sine, cosine: the numbers with 15 bits after the point.
func logTangent(sine, cosine int) int {
	sineBits, cosineBits := bits.Len(uint(sine)), bits.Len(uint(cosine))
	sine <<= 15 - sineBits
	cosine <<= 15 - cosineBits
	return (sineBits-cosineBits)<<11 + roundedProduct(sine, roundedProduct(sine, -2597)+7932) -
		roundedProduct(cosine, roundedProduct(cosine, -2597)+7932)
}

// pulsesFor returns the index of the number of pulses that needs approximately a number of bits.
//
// Parameters:
//   - cache: refer to celtCacheBits.
//   - bits: the number of bits.
func pulsesFor(cache []uint8, bits int) int {
	low, high := 0, int(cache[0])
	bits--
	for range 6 {
		if center := (low + high + 1) >> 1; int(cache[center]) >= bits {
			high = center
		} else {
			low = center
		}
	}
	lower := -1
	if low > 0 {
		lower = int(cache[low])
	}
	if bits-lower <= int(cache[high])-bits {
		return low
	}
	return high
}

// bitsFor returns the number of bits for an index from pulsesFor.
//
// Parameters:
//   - cache: refer to celtCacheBits.
//   - index: the index.
func bitsFor(cache []uint8, index int) int {
	if index == 0 {
		return 0
	}
	return int(cache[index]) + 1
}

// rotatePairs rotates each pair of numbers with a given distance, first from the start and then from the end.
//
// Parameters:
//   - x: the vector.
//   - distance: the distance.
//   - c, s: the cosine and the sine of the angle.
func rotatePairs(x []float32, distance int, c, s float32) {
	// The conversions make sure that the results are the same on all computers.
	for i := range len(x) - distance {
		a, b := x[i], x[i+distance]
		x[i+distance] = float32(c*b) + float32(s*a)
		x[i] = float32(c*a) - float32(s*b)
	}
	for i := len(x) - 2*distance - 1; i >= 0; i-- {
		a, b := x[i], x[i+distance]
		x[i+distance] = float32(c*b) + float32(s*a)
		x[i] = float32(c*a) - float32(s*b)
	}
}

// rotate moves a part of each pulse to the adjacent frequencies. This prevents single tones in the sound.
//
// Parameters:
//   - x: the vector.
//   - blocks: the number of short blocks in it.
//   - pulses: the number of pulses.
//   - spread: the strength of the rotation.
//   - backward: true for the encoder.
func rotate(x []float32, blocks, pulses, spread int, backward bool) {
	size := len(x)
	if 2*pulses >= size || spread == spreadNone {
		return
	}
	gain := float32(size) / float32(size+(20-5*spread)*pulses)
	angle := float32(math.Pi * float64(gain) * float64(gain) / 4)
	c, s := libm.Cos32(angle), libm.Sin32(angle)

	// The second distance is approximately the square root of the size of a block.
	distance := 0
	if size >= blocks<<3 {
		distance = 1
		for (distance*distance+distance)*blocks+blocks>>2 < size {
			distance++
		}
	}
	size /= blocks
	for i := range blocks {
		block := x[i*size:][:size]
		if backward {
			rotatePairs(block, 1, c, -s)
			if distance > 0 {
				rotatePairs(block, distance, s, -c)
			}
			continue
		}
		if distance > 0 {
			rotatePairs(block, distance, s, c)
		}
		rotatePairs(block, 1, c, s)
	}
}

// blocksWithPulses returns one bit for each block that has pulses.
//
// Parameters:
//   - y: the pulses.
//   - blocks: the number of blocks.
func blocksWithPulses(y []int32, blocks int) uint32 {
	if blocks <= 1 {
		return 1
	}
	mask, size := uint32(0), len(y)/blocks
	for i := range blocks {
		for _, v := range y[i*size:][:size] {
			if v != 0 {
				mask |= 1 << i
				break
			}
		}
	}
	return mask
}

// mergeStereo converts the middle and the side to the left channel and the right channel.
//
// Parameters:
//   - x, y: the middle and the side. The function replaces them.
//   - middle: the gain of the middle.
func mergeStereo(x, y []float32, middle float32) {
	product, side := float32(0), float32(0)
	for i, v := range y {
		product += float32(x[i] * v)
		side += float32(v * v)
	}
	product = float32(product * middle)
	square := float32(middle * middle)
	left, right := square+side-float32(2*product), square+side+float32(2*product)
	if left < 6e-4 || right < 6e-4 {
		copy(y, x)
		return
	}
	leftGain, rightGain := 1/sqrt32(left), 1/sqrt32(right)
	for i, v := range x {
		m, s := float32(middle*v), y[i]
		x[i], y[i] = leftGain*(m-s), rightGain*(m+s)
	}
}

// reorder changes the order of the numbers of several blocks.
//
// Parameters:
//   - x: the numbers.
//   - blocks: the number of blocks.
//   - hadamard: true if the blocks have the order of a Hadamard transform.
//   - interleave: true to put the first numbers of all blocks together, or false for the opposite.
func (f *celtFrame) reorder(x []float32, blocks int, hadamard, interleave bool) {
	order := celtHadamardOrder[30:]
	if hadamard {
		order = celtHadamardOrder[blocks-2:]
	}
	size, memory := len(x)/blocks, f.reorderMemory[:len(x)]
	for i := range blocks {
		from := int(order[i]) * size
		for j := range size {
			if interleave {
				memory[j*blocks+i] = x[from+j]
			} else {
				memory[from+j] = x[j*blocks+i]
			}
		}
	}
	copy(x, memory)
}

// haar replaces each pair of blocks by their sum and their difference.
//
// Parameters:
//   - x: the numbers.
//   - blocks: the number of blocks.
func haar(x []float32, blocks int) {
	for ; len(x) >= 2*blocks; x = x[2*blocks:] {
		first, second := x[:blocks], x[blocks:2*blocks]
		for i, a := range first {
			b := second[i]
			first[i] = float32(float64(a+b) * (1 / math.Sqrt2))
			second[i] = float32(float64(a-b) * (1 / math.Sqrt2))
		}
	}
}

// angleSteps returns the number of steps for the angle between two parts.
//
// Parameters:
//   - size: the number of frequencies in each part.
//   - bits: the available bits.
//   - offset, cap: the parameters of the band.
//   - isStereo: true if the parts are two channels.
func angleSteps(size, bits, offset, cap int, isStereo bool) int {
	numbers := 2*size - 1
	if isStereo && size == 2 {
		numbers--
	}
	// This limit makes sure that sufficient bits are left for one pulse in the side.
	limit := min(bits-cap-4*byteBits, (bits+numbers*offset)/numbers, 8*byteBits)
	if limit < byteBits/2 {
		return 1
	}
	return (int(celtAngleSteps[limit&7])>>(14-limit>>3) + 1) >> 1 << 1
}

// vectorAt finds the vector with an index.
//
// Parameters:
//   - y: the function fills it.
//   - pulses: the number of pulses in the vector.
//   - index: the index.
//
// The result is the square of the length.
func vectorAt(y []int32, pulses int, index uint32) uint64 {
	square := uint64(0)
	for ; len(y) > 2; y = y[1:] {
		if pulses == 0 {
			clear(y)
			return square
		}
		// The vectors with a negative first number come after the other vectors.
		n, before := len(y), pulses
		half, first := countOf(&vectorCounts, n, pulses+1), countOf(&vectorCounts, n, pulses)
		isNegative := index >= half
		if isNegative {
			index -= half
		}
		for first > index { // The number for zero pulses is 0.
			pulses--
			first = countOf(&vectorCounts, n, pulses)
		}
		index -= first
		square += setPulses(&y[0], before-pulses, isNegative)
	}
	before := pulses
	isNegative := index >= uint32(2*pulses+1)
	if isNegative {
		index -= uint32(2*pulses + 1)
	}
	if pulses = int(index+1) / 2; pulses > 0 {
		index -= uint32(2*pulses - 1)
	}
	square += setPulses(&y[0], before-pulses, isNegative)
	return square + setPulses(&y[1], pulses, index != 0)
}

// setPulses sets one number of a vector, and returns its square.
//
// Parameters:
//   - y: the number.
//   - count: the number of pulses.
//   - isNegative: the sign.
func setPulses(y *int32, count int, isNegative bool) uint64 {
	*y = int32(count)
	if isNegative {
		*y = -*y
	}
	return uint64(count * count)
}

// decodePulses reads a vector of pulses.
//
// Parameters:
//   - x: the function sets it to the vector with the length gain.
//   - pulses: the number of pulses.
//   - blocks: the number of short blocks.
//   - gain: the length.
//
// The result has one bit for each block with pulses.
func (f *celtFrame) decodePulses(x []float32, pulses, blocks int, gain float32) uint32 {
	y := f.pulseMemory[:len(x)]
	count := countOf(&vectorCounts, len(x), pulses) + countOf(&vectorCounts, len(x), pulses+1)
	gain /= sqrt32(float32(vectorAt(y, pulses, f.uniform(0, count))))
	for i, v := range y {
		x[i] = gain * float32(v)
	}
	rotate(x, blocks, pulses, f.spread, false)
	return blocksWithPulses(y, blocks)
}

// codePart writes or reads the spectrum of a band or of a part of it.
//
// Parameters:
//   - p: the properties of the part.
//   - x: the spectrum. It is normalized: its length is 1.
//   - y: the spectrum of the second channel, or nil.
//   - folding: the spectrum for a part without pulses, or nil if there is none.
//   - output: the function writes the spectrum there for the folding of later bands. It is nil for a part of a band.
//   - memory: memory for a copy of folding, or nil for the second half of a band.
//
// The result has one bit for each block with pulses.
func (f *celtFrame) codePart(p part, x, y, folding, output, memory []float32) uint32 {
	if len(x) == 1 {
		f.codeSigns(x, y)
		if output != nil {
			output[0] = x[0]
		}
		return 1
	}
	if y != nil {
		return f.codeStereo(p, x, y, folding, output, memory)
	}
	if p.level > 0 {
		return f.codeHalves(p, x, folding, memory)
	}

	// Change the relation between the time resolution and the frequency resolution.
	change, recombine, divide := f.resolution[p.band], 0, 0
	if change > 0 {
		recombine = change
	}
	isLong, size := p.blocks == 1, len(x)/p.blocks
	if folding != nil {
		folding = folding[:len(x)]
		if recombine > 0 || size&1 == 0 && change < 0 || p.blocks > 1 {
			copy(memory, folding)
			folding = memory[:len(x)]
		}
	}
	source := folding // The encoder changes the spectrum. The decoder changes the spectrum for the folding.
	if f.isEncoder {
		source = x
	}
	for k := range recombine {
		haar(source, 1<<k)
		p.fill = uint32(celtInterleave[p.fill&0xF]) | uint32(celtInterleave[p.fill>>4])<<2
	}
	p.blocks >>= recombine
	size <<= recombine
	for ; size&1 == 0 && change < 0; change++ {
		haar(source, p.blocks)
		p.fill |= p.fill << p.blocks
		p.blocks <<= 1
		size >>= 1
		divide++
	}
	if p.blocks > 1 && source != nil {
		f.reorder(source, p.blocks<<recombine, isLong, false)
	}

	mask := f.codeHalves(p, x, folding, memory)

	// Do the opposite.
	if p.blocks > 1 {
		f.reorder(x, p.blocks<<recombine, isLong, true)
	}
	for range divide {
		p.blocks >>= 1
		mask |= mask >> p.blocks
		haar(x, p.blocks)
	}
	for k := range recombine {
		mask = uint32(celtDeinterleave[mask])
		haar(x, 1<<k)
	}
	p.blocks <<= recombine
	if output != nil {
		scale := sqrt32(float32(len(x)))
		for i, v := range x {
			output[i] = scale * v
		}
	}
	return mask & (1<<p.blocks - 1)
}

// codeSigns writes or reads a band with one frequency. It has only a sign.
//
// Parameters:
//   - x, y: refer to codePart.
func (f *celtFrame) codeSigns(x, y []float32) {
	for _, v := range [2][]float32{x, y} {
		if v == nil {
			continue
		}
		isNegative := uint32(0)
		if f.bandLeft >= byteBits {
			if v[0] < 0 {
				isNegative = 1
			}
			isNegative = f.raw(isNegative, 1)
			f.bandLeft -= byteBits
		}
		v[0] = 1 - 2*float32(isNegative)
	}
}

// split describes the division of a part into two parts.
type split struct {
	angle         int // The ratio of the parts. The first part is zero for 16384.
	isOpposite    bool
	first, second int // The gains of the parts with 15 bits after the point.
	difference    int // The difference between the bits of the two parts.
	used          int // The number of bits for the angle.
}

// codeAngle writes or reads the angle between two parts.
//
// Parameters:
//   - p: the properties of the part. The function subtracts the bits of the angle, and it removes bits from fill.
//   - x, y: the two parts.
//   - isStereo: true if the parts are two channels.
//   - blocks: the number of blocks before the division.
func (f *celtFrame) codeAngle(p *part, x, y []float32, isStereo bool, blocks int) split {
	size := len(x)
	limit := int(celtLogRanges[p.band]) + p.size*byteBits
	offset := limit>>1 - 4
	if isStereo && size == 2 {
		offset = limit>>1 - 16
	}
	steps := 1
	if !isStereo || p.band < f.intensityBand {
		steps = angleSteps(size, p.bits, offset, limit, isStereo)
	}
	var s split
	before := f.tellFraction()
	if f.isEncoder {
		s.angle, s.isOpposite = f.prepareAngle(p.band, x, y, steps, isStereo)
	}
	switch {
	case steps != 1:
		if isStereo && size > 2 {
			s.angle = f.step(s.angle, steps/2)
		} else if isStereo || blocks > 1 {
			s.angle = int(f.uniform(uint32(s.angle), uint32(steps+1)))
		} else {
			s.angle = f.triangle(s.angle, steps)
		}
		s.angle = s.angle * 16384 / steps
	case isStereo && p.bits > 2*byteBits && f.bandLeft > 2*byteBits:
		s.isOpposite = f.flag(s.isOpposite, 2) && !f.keepPhase
	default:
		s.isOpposite = false
	}
	s.used = f.tellFraction() - before
	p.bits -= s.used

	switch s.angle {
	case 0:
		s.first, s.second, s.difference = 32767, 0, -16384
		p.fill &= 1<<p.blocks - 1
	case 16384:
		s.first, s.second, s.difference = 0, 32767, 16384
		p.fill &= (1<<p.blocks - 1) << p.blocks
	default:
		// This allocation gives the smallest error.
		s.first, s.second = cosine(s.angle), cosine(16384-s.angle)
		s.difference = roundedProduct((size-1)<<7, logTangent(s.second, s.first))
	}
	return s
}

// codeStereo is codePart for a band with two channels.
func (f *celtFrame) codeStereo(p part, x, y, folding, output, memory []float32) uint32 {
	fill := p.fill
	s := f.codeAngle(&p, x, y, true, p.blocks)
	middle, side := float32(s.first)/32768, float32(s.second)/32768
	var mask uint32
	if len(x) == 2 {
		p.fill = fill
		mask = f.codePair(p, &s, x, y, folding, output, memory, middle, side)
	} else {
		mask = f.codeTwo(p, &s, x, y, folding, nil, output, memory, 1, side)
		mergeStereo(x, y, middle)
	}
	if s.isOpposite {
		for i := range y {
			y[i] = -y[i]
		}
	}
	return mask
}

// codePair writes or reads a band with two frequencies and two channels. The side is orthogonal to the middle. Thus it has
// only a sign.
//
// Parameters:
//   - p, x, y, folding, output, memory: refer to codePart.
//   - s: the angle.
//   - middle, side: the gains.
func (f *celtFrame) codePair(p part, s *split, x, y, folding, output, memory []float32, middle, side float32) uint32 {
	signBits := 0
	if s.angle != 0 && s.angle != 16384 {
		signBits = byteBits
	}
	p.bits -= signBits
	f.bandLeft -= s.used + signBits
	large, small := x, y
	if s.angle > 8192 {
		large, small = y, x
	}
	sign := float32(1)
	if signBits > 0 {
		isNegative := uint32(0)
		if f.isEncoder && float32(large[0]*small[1])-float32(large[1]*small[0]) < 0 {
			isNegative = 1
		}
		if f.raw(isNegative, 1) != 0 {
			sign = -1
		}
	}
	mask := f.codePart(p, large, nil, folding, output, memory)
	small[0], small[1] = -sign*large[1], sign*large[0]
	for i := range x {
		m, d := float32(x[i]*middle), float32(y[i]*side)
		x[i], y[i] = m-d, m+d
	}
	return mask
}

// codeTwo writes or reads two parts. The part with more bits is the first one in the stream. If it does not use all its bits,
// the other part gets them.
//
// Parameters:
//   - p: the properties of each part, with the bits for both parts.
//   - s: the angle.
//   - x, y: the parts.
//   - xFolding, yFolding, output, memory: refer to codePart. Only the first part uses output and memory.
//   - xGain, yGain: the gains.
//
// The result has the bits of both parts at the same position.
func (f *celtFrame) codeTwo(p part, s *split, x, y, xFolding, yFolding, output, memory []float32, xGain, yGain float32) uint32 {
	first, second := p, p
	first.gain, second.gain = xGain, yGain
	second.fill >>= p.blocks
	if first.bits = (p.bits - s.difference) / 2; first.bits < 0 {
		first.bits = 0
	} else if first.bits > p.bits {
		first.bits = p.bits
	}
	second.bits = p.bits - first.bits
	f.bandLeft -= s.used

	// spare returns the bits that a part did not use, without a small reserve.
	before := f.bandLeft
	spare := func(bits int) int { return max(bits-(before-f.bandLeft)-3*byteBits, 0) }
	var firstMask, secondMask uint32
	if first.bits >= second.bits {
		firstMask = f.codePart(first, x, nil, xFolding, output, memory)
		if s.angle != 0 {
			second.bits += spare(first.bits)
		}
		secondMask = f.codePart(second, y, nil, yFolding, nil, nil)
	} else {
		secondMask = f.codePart(second, y, nil, yFolding, nil, nil)
		if s.angle != 16384 {
			first.bits += spare(second.bits)
		}
		firstMask = f.codePart(first, x, nil, xFolding, output, memory)
	}
	return firstMask | secondMask<<p.shift
}

// codeHalves writes or reads a part of one channel. If the part has too many bits, the function divides it.
//
// Parameters: refer to codePart.
func (f *celtFrame) codeHalves(p part, x, folding, memory []float32) uint32 {
	cache := celtCacheBits[max(int(celtCacheIndex[(p.size+1)*maxBands+p.band]), 0):]
	if p.size < 0 || p.bits <= int(cache[cache[0]])+12 || len(x) <= 2 {
		return f.codeVector(p, cache, x, folding)
	}
	half, blocks := len(x)/2, p.blocks
	gain := p.gain
	p.level++
	p.size--
	if blocks == 1 {
		p.fill = p.fill&1 | p.fill<<1
	}
	p.blocks = (blocks + 1) >> 1
	p.shift = blocks >> 1
	s := f.codeAngle(&p, x[:half], x[half:], false, blocks)
	if blocks > 1 && s.angle&0x3FFF != 0 {
		// Give more bits to the block with the smaller energy. The ear hears its error.
		if s.angle > 8192 {
			s.difference -= s.difference >> (4 - p.size)
		} else {
			s.difference = min(0, s.difference+half<<3>>(5-p.size))
		}
	}
	var second []float32
	if folding != nil {
		second = folding[half:]
	}
	return f.codeTwo(p, &s, x[:half], x[half:], folding, second, nil, memory,
		gain*(float32(s.first)/32768), gain*(float32(s.second)/32768))
}

// codeVector writes or reads a vector of pulses. Without pulses, it copies another band or uses random numbers.
//
// Parameters:
//   - p, x, folding: refer to codePart.
//   - cache: refer to celtCacheBits.
func (f *celtFrame) codeVector(p part, cache []uint8, x, folding []float32) uint32 {
	index := pulsesFor(cache, p.bits)
	used := bitsFor(cache, index)
	f.bandLeft -= used
	for f.bandLeft < 0 && index > 0 {
		f.bandLeft += used
		index--
		used = bitsFor(cache, index)
		f.bandLeft -= used
	}
	if index > 0 {
		pulses := index
		if index >= 8 {
			pulses = (8 + index&7) << (index>>3 - 1)
		}
		if f.isEncoder {
			return f.encodePulses(x, pulses, p.blocks, p.gain)
		}
		return f.decodePulses(x, pulses, p.blocks, p.gain)
	}

	all := uint32(1)<<p.blocks - 1
	p.fill &= all
	switch {
	case p.fill == 0:
		clear(x)
		return 0
	case folding == nil:
		for i := range x {
			x[i] = float32(int32(f.random()) >> 20)
		}
		p.fill = all
	default:
		for i := range x {
			// This noise is 48 dB below the usual level.
			noise := float32(-1.0 / 256)
			if f.random()&0x8000 != 0 {
				noise = 1.0 / 256
			}
			x[i] = folding[i] + noise
		}
	}
	normalize(x, p.gain)
	return p.fill
}
