// Vorbis I decoder
// Author: Denes Balatoni ( dbalatoni programozo hu )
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

// Ported to Go from libavcodec/vorbisdec.c in FFmpeg 9.1.

package vorbis

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// floor makes the approximate form of the spectrum of a channel.
type floor interface {
	// decode reads the data of one channel. The result is false if the channel is silent. The parameters are:
	//   - r: the reader for the packet.
	//   - dst: the function writes the factors to it. It has the length for a long block, also if the block is short. The
	//     factors that are in use are zero before that.
	//   - size: 1 for a long block and 0 for a short block.
	decode(r *bitio.LittleReader, dst []float32, size int) (bool, error)
}

// spectralFloor is a floor of type 0. It uses line spectral pairs, which are the coefficients of a filter.
type spectralFloor struct {
	order         int
	bands         int       // The number of steps on the Bark scale.
	maps          [2][]int  // The step of each frequency, for short blocks and for long blocks.
	cosines       []float32 // The cosine of each step, multiplied by 2.
	amplitudeBits int
	amplitude     uint64 // The highest amplitude in dB.
	codebooks     []*codebook
	pairs         []float32
}

// bark converts a frequency to the Bark scale.
//
// Parameters:
//   - frequency: the frequency in Hz.
func bark(frequency float32) float64 {
	return float64(float64(float32(13.1))*math.Atan(float64(float32(0.00074*frequency)))) +
		float64(float64(float32(2.24))*math.Atan(float64(float32(float32(1.85e-8*frequency)*frequency)))) +
		float64(float32(1e-4*frequency))
}

// readSpectralFloor reads the parameters of a floor of type 0.
func (r *setupReader) readSpectralFloor() (floor, error) {
	f := &spectralFloor{order: int(r.Bits(8))}
	rate := int(r.Bits(16))
	f.bands = int(r.Bits(16))
	if f.order == 0 || rate == 0 || f.bands == 0 {
		return nil, incorrect("floor")
	}
	f.amplitudeBits, f.amplitude = int(r.Bits(6)), uint64(r.Bits(8))
	f.codebooks = make([]*codebook, r.Bits(4)+1)
	longest := 0
	for i := range f.codebooks {
		number, err := r.index(8, len(r.codebooks))
		if err != nil {
			return nil, err
		}
		f.codebooks[i] = &r.codebooks[number]
		longest = max(longest, r.codebooks[number].dimensions)
	}
	f.pairs = make([]float32, f.order+longest)
	for i, size := range r.format.sizes {
		f.maps[i] = make([]int, size/2)
		scale := float64(f.bands) / bark(float32(rate)/2)
		for j := range f.maps[i] {
			frequency := float32(rate*j) / float32(size)
			f.maps[i][j] = min(int(math.Floor(float64(bark(frequency)*scale))), f.bands-1)
		}
	}
	f.cosines = make([]float32, f.bands)
	step := float32(math.Pi / float64(f.bands))
	for i := range f.cosines {
		f.cosines[i] = float32(2 * libm.Cos64To32(float64(step*float32(i))))
	}
	return f, nil
}

// decode implements [floor].
func (f *spectralFloor) decode(r *bitio.LittleReader, dst []float32, size int) (bool, error) {
	amplitude := r.Bits64(f.amplitudeBits)
	if amplitude == 0 {
		return false, nil
	}
	number := int(r.Bits(widthOf(len(f.codebooks))))
	if number >= len(f.codebooks) {
		number = 0
	}
	book := f.codebooks[number]
	if len(book.vectors) == 0 {
		return false, incorrect("codebook of a floor")
	}
	last := float32(0)
	for i := 0; i < f.order; i += book.dimensions {
		code := int(r.VLC(book.codes))
		if code < 0 {
			return false, incorrect("floor")
		}
		for j, v := range book.vectors[code*book.dimensions:][:book.dimensions] {
			f.pairs[i+j] = v + last
		}
		last = f.pairs[i+book.dimensions-1]
	}
	pairs := f.pairs[:f.order]
	for i, v := range pairs {
		pairs[i] = float32(2 * libm.Cos64To32(float64(v)))
	}

	highest := float64(uint64(1)<<f.amplitudeBits - 1)
	bands := f.maps[size]
	for i := 0; i < len(bands); {
		band := bands[i]
		cosine := f.cosines[band]
		p, q := float32(0.5), float32(0.5)
		for j := 1; j < len(pairs); j += 2 {
			q *= pairs[j-1] - cosine
			p *= pairs[j] - cosine
		}
		if len(pairs)%2 == 0 {
			p = float32(p * float32(p*(2-cosine)))
			q = float32(q * float32(q*(2+cosine)))
		} else {
			q = float32(q * (cosine - pairs[len(pairs)-1]))
			p = float32(p * float32(p*(4-float32(cosine*cosine))))
			q = float32(q * q)
		}
		if p+q == 0 {
			return false, incorrect("floor")
		}
		decibels := float64(amplitude*f.amplitude)/(highest*math.Sqrt(float64(p+q))) - float64(f.amplitude)
		value := libm.Exp64To32(decibels * float64(float32(0.11512925)))
		for ; i < len(bands) && bands[i] == band; i++ {
			dst[i] = value
		}
	}
	return true, nil
}

// curveFloor is a floor of type 1. It is a [curve].
type curveFloor struct {
	*curve
	classes    []pointClass // The class of each group of points.
	multiplier int
	limit      int // The largest height plus one.
}

// pointClass tells which codebooks a group of points uses.
type pointClass struct {
	dimensions int       // The number of points.
	bits       int       // The number of bits that select a codebook.
	selector   *codebook // It is nil if there is only one codebook.
	books      []*codebook
}

// readCurveFloor reads the parameters of a floor of type 1.
func (r *setupReader) readCurveFloor() (floor, error) {
	numbers := make([]uint32, r.Bits(5))
	count := uint32(0)
	for i := range numbers {
		numbers[i] = r.Bits(4)
		count = max(count, numbers[i]+1)
	}
	classes := make([]pointClass, count)
	for i := range classes {
		c := &classes[i]
		c.dimensions, c.bits = int(r.Bits(3))+1, int(r.Bits(2))
		if c.bits > 0 {
			number, err := r.index(8, len(r.codebooks))
			if err != nil {
				return nil, err
			}
			c.selector = &r.codebooks[number]
		}
		c.books = make([]*codebook, 1<<c.bits)
		for j := range c.books {
			number := int(r.Bits(8)) - 1
			if number >= len(r.codebooks) {
				return nil, incorrect("codebook of a floor")
			}
			if number >= 0 {
				c.books[j] = &r.codebooks[number]
			}
		}
	}
	multiplier, width := int(r.Bits(2))+1, int(r.Bits(4))
	if width == 0 && len(numbers) > 0 || 1<<width > r.format.sizes[1]/2 {
		return nil, incorrect("range of a floor")
	}
	f := &curveFloor{multiplier: multiplier, limit: [...]int{256, 128, 86, 64}[multiplier-1]}
	positions := []int{0, 1 << width}
	for _, number := range numbers {
		f.classes = append(f.classes, classes[number])
		for range classes[number].dimensions {
			positions = append(positions, int(r.Bits(width)))
		}
	}
	var err error
	f.curve, err = newCurve(positions)
	return f, err
}

// maxPoints is the largest number of points in a [curveFloor].
const maxPoints = 2 + 31*8

// decode implements [floor].
func (f *curveFloor) decode(r *bitio.LittleReader, dst []float32, _ int) (bool, error) {
	if !r.Flag() {
		return false, nil
	}
	var heights [maxPoints]uint16
	var used [maxPoints]bool
	used[0], used[1] = true, true
	heights[0], heights[1] = uint16(r.Bits(widthOf(f.limit-1))), uint16(r.Bits(widthOf(f.limit-1)))
	index := 2
	for i := range f.classes {
		c := &f.classes[i]
		selected := int32(0)
		if c.selector != nil {
			selected = r.VLC(c.selector.codes)
		}
		for range c.dimensions {
			book := c.books[selected&(1<<c.bits-1)]
			selected = int32(uint32(selected) >> c.bits)
			difference := int32(0)
			if book != nil {
				if difference = r.VLC(book.codes); difference < 0 {
					return false, incorrect("floor")
				}
			}
			predicted, low, high := f.predict(index, heights[:]), f.points[index].low, f.points[index].high
			if difference != 0 {
				used[low], used[high], used[index] = true, true, true
				predicted = f.move(predicted, int(difference))
			}
			heights[index] = uint16(min(max(predicted, 0), math.MaxUint16))
			index++
		}
	}
	// The end of the curve can be before or after the end of the block.
	f.render(dst[:f.points[1].x], heights[:], used[:], f.multiplier)
	return true, nil
}

// move adds a difference to a predicted height. While there is space on both sides, the lowest bit is the sign. After that,
// all numbers go to the side that has more space.
//
// Parameters:
//   - predicted: the predicted height.
//   - difference: the number from the stream. It is more than zero.
func (f *curveFloor) move(predicted, difference int) int {
	above, below := f.limit-predicted, predicted
	// As in FFmpeg, a height that is too large gives a very large space.
	switch room := 2 * min(uint32(above), uint32(below)); {
	case uint32(difference) >= room && uint32(above) > uint32(below):
		return difference
	case uint32(difference) >= room:
		return int(int32(f.limit - difference - 1))
	case difference%2 != 0:
		return predicted - (difference+1)/2
	}
	return predicted + difference/2
}
