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

import (
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// levelDecay returns the part of the slow level that a new sample removes.
//
// Parameters:
//   - level: the level.
func levelDecay(level int32) int32 { return (level + 0x80) >> 8 }

// entropy contains the state of the codes of one channel.
type entropy struct {
	medians      [3]int32
	slowLevel    int32
	errorLimit   int32 // The largest permitted error of a sample. It is zero for a lossless stream.
	bitRate      uint32
	bitRateDelta uint32
}

// median returns one of the limits between the parts of the code.
//
// Parameters:
//   - i: the index of the limit.
func (e *entropy) median(i int) uint32 { return uint32(e.medians[i]>>4 + 1) }

// decrease makes a limit smaller, because a sample was below it.
//
// Parameters:
//   - i: the index of the limit.
func (e *entropy) decrease(i int) {
	e.medians[i] -= (e.medians[i] + 128>>i - 2) / (128 >> i) * 2
}

// increase makes a limit larger, because a sample was above it.
//
// Parameters:
//   - i: the index of the limit.
func (e *entropy) increase(i int) {
	e.medians[i] += (e.medians[i] + 128>>i) / (128 >> i) * 5
}

// residualReader reads the differences between the samples and the prediction.
type residualReader struct {
	bitio.LittleReader
	channels      [2]entropy
	isHybrid      bool // The stream does not contain all bits of the samples.
	hasBitRate    bool // The largest error comes from the bit rate.
	isStereo      bool
	isZero, isOne bool   // The previous code gave these facts about the first part of the next one.
	zeros         uint32 // The number of samples with the value zero that follow.
}

// ones reads the ones before the next zero, and the zero. It reads 33 ones at most.
func (r *residualReader) ones() int {
	const longest = 33
	n := bits.TrailingZeros32(^r.Peek(32))
	if n < 32 {
		r.Skip(n + 1)
		return n
	}
	r.Skip(32)
	if r.Flag() {
		return longest
	}
	return longest - 1
}

// longNumber reads a number whose size comes before it.
//
// Parameters:
//   - size: the number of bits, from 2 to 32. The first bit is always one, and it is not in the stream.
func (r *residualReader) longNumber(size int) (v uint32, ok bool) {
	if size >= 32 || r.Left() < size-1 {
		return 0, false
	}
	return r.Bits(size-1) | 1<<(size-1), true
}

// read reads the samples of a block before the prediction.
//
// Parameters:
//   - dst: the function fills the samples of each channel.
//
// The result is the number of samples that have correct data.
func (r *residualReader) read(dst [2][]int32) (samples int) {
	left := dst[0]
	if !r.isStereo {
		for i := range left {
			v, ok := r.sample(0)
			if !ok {
				return i
			}
			left[i] = v
		}
		return len(left)
	}
	right := dst[1][:len(left)]
	for i := range left {
		a, ok := r.sample(0)
		if !ok {
			return i
		}
		b, ok := r.sample(1)
		if !ok {
			return i
		}
		left[i], right[i] = a, b
	}
	return len(left)
}

// sample reads one sample. The result ok is false at the end of the data.
//
// Parameters:
//   - channel: the index of the channel.
func (r *residualReader) sample(channel int) (v int32, ok bool) {
	c := &r.channels[channel]
	if uint32(r.channels[0].medians[0]) < 2 && uint32(r.channels[1].medians[0]) < 2 && !r.isZero && !r.isOne {
		if isZero, ok := r.zeroRun(c); isZero || !ok {
			return 0, ok
		}
	}
	part, ok := r.part()
	if !ok {
		return 0, false
	}
	if r.isHybrid && channel == 0 && !r.updateErrorLimits() {
		return 0, false
	}

	base, size := uint32(0), uint32(0)
	if part == 0 {
		size = c.median(0) - 1
		c.decrease(0)
	} else {
		base = c.median(0)
		c.increase(0)
		if part == 1 {
			size = c.median(1) - 1
			c.decrease(1)
		} else {
			base, size = base+c.median(1), c.median(2)-1
			c.increase(1)
			if part == 2 {
				c.decrease(2)
			} else {
				base += (size + 1) * (part - 2)
				c.increase(2)
			}
		}
	}

	if c.errorLimit == 0 {
		base += r.tail(size)
		if r.Left() <= 0 {
			return 0, false
		}
	} else if base, ok = r.approximate(base, size, uint32(c.errorLimit)); !ok {
		return 0, false
	}
	isNegative := r.Flag()
	if r.hasBitRate {
		c.slowLevel += log(base) - levelDecay(c.slowLevel)
	}
	if isNegative {
		return ^int32(base), true
	}
	return int32(base), true
}

// zeroRun finds if the next sample is part of a group of zeros.
//
// Parameters:
//   - c: the channel of the sample.
func (r *residualReader) zeroRun(c *entropy) (isZero, ok bool) {
	if r.zeros > 0 {
		r.zeros--
	} else {
		size := r.ones()
		r.zeros = uint32(size)
		if size >= 2 {
			if r.zeros, ok = r.longNumber(size); !ok {
				return false, false
			}
		} else if r.Left() < 0 {
			return false, false
		}
		if r.zeros > 0 {
			r.channels[0].medians, r.channels[1].medians = [3]int32{}, [3]int32{}
		}
	}
	if r.zeros == 0 {
		return false, true
	}
	c.slowLevel -= levelDecay(c.slowLevel)
	return true, true
}

// part reads the first part of a code, which tells the limits between which the sample is.
func (r *residualReader) part() (part uint32, ok bool) {
	if r.isZero {
		r.isZero = false
		return 0, true
	}
	const longest = 16 // This number of ones shows that a different code follows.
	part = uint32(r.ones())
	if r.Left() < 0 {
		return 0, false
	}
	if part == longest {
		size := r.ones()
		more := uint32(size)
		if size >= 2 {
			if more, ok = r.longNumber(size); !ok {
				return 0, false
			}
		} else if r.Left() < 0 {
			return 0, false
		}
		part += more
	}
	wasOne := r.isOne
	r.isOne = part&1 != 0
	r.isZero = !r.isOne
	part >>= 1
	if wasOne {
		part++
	}
	return part, true
}

// tail reads a number that is not larger than a limit.
//
// Parameters:
//   - limit: the limit.
func (r *residualReader) tail(limit uint32) uint32 {
	if limit == 0 {
		return 0
	}
	size := bits.Len32(limit) - 1
	short := uint32(uint64(2)<<size - uint64(limit) - 1) // The numbers below this one have the smaller size.
	v := r.Bits(size)
	if int32(v) >= int32(short) {
		v = v*2 - short + r.Bits(1)
	}
	return v
}

// approximate reads the first bits of a number, until the error is sufficiently small.
//
// Parameters:
//   - base: the smallest value of the number.
//   - size: the difference between the largest and the smallest value.
//   - limit: the largest permitted error.
func (r *residualReader) approximate(base, size, limit uint32) (v uint32, ok bool) {
	middle := func() uint32 { return (base*2 + size + 1) >> 1 }
	mid := middle()
	for int32(size) > int32(limit) {
		if r.Left() <= 0 {
			return 0, false
		}
		if r.Flag() {
			size -= mid - base
			base = mid
		} else {
			size = mid - base - 1
		}
		mid = middle()
	}
	return mid, true
}

// updateErrorLimits calculates the largest errors for the next samples. The result is false if the bit rate is too high.
func (r *residualReader) updateErrorLimits() bool {
	count := 1
	if r.isStereo {
		count = 2
	}
	var rate, level [2]int32
	for i := range r.channels[:count] {
		c := &r.channels[i]
		if c.bitRate > math.MaxUint32-c.bitRateDelta {
			return false
		}
		c.bitRate += c.bitRateDelta
		rate[i], level[i] = int32(c.bitRate>>16), levelDecay(c.slowLevel)
	}
	if r.isStereo && r.hasBitRate {
		balance := (level[1] - level[0] + rate[1] + 1) >> 1
		switch {
		case balance > rate[0]:
			rate[0], rate[1] = 0, rate[0]*2
		case -balance > rate[0]:
			rate[0], rate[1] = rate[0]*2, 0
		default:
			rate[0], rate[1] = rate[0]-balance, rate[0]+balance
		}
	}
	for i := range r.channels[:count] {
		limit := rate[i]
		if r.hasBitRate {
			if limit = level[i] - rate[i] + 0x100; limit <= 0 {
				r.channels[i].errorLimit = 0
				continue
			}
		}
		r.channels[i].errorLimit = exp(int16(limit))
	}
	return true
}
