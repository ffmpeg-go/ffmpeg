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

package vorbis

import (
	"math/rand/v2"

	"github.com/avsuite-go/ffmpeg/avcodec/xiph"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// syntheticStream writes correct streams with random contents. The encoder of FFmpeg uses only a few parts of the format, and
// these streams use all of them.
type syntheticStream struct {
	*rand.Rand
	channels    int
	short, long int // The sizes of the blocks. The sizes are powers of 2, and these numbers are the exponents.

	w bitio.LittleWriter
}

// These are the positions of the codebooks.
const (
	classCodes   = iota // The classes of the residues.
	heightCodes         // The heights of a floor of type 1.
	pairCodes           // The line spectral pairs for a floor of type 0.
	firstVectors        // The first codebook for the residues.
)

// vectorSizes contains the dimensions of the codebooks for the residues.
var vectorSizes = []int{1, 2, 3, 4, 8, 6}

const (
	syntheticClasses  = 3
	syntheticResidues = 3
	syntheticFloors   = 3
	syntheticMappings = 6
)

// numbers writes numbers.
//
// Parameters:
//   - fields: the number of bits and the value of each number.
func (s *syntheticStream) numbers(fields ...int) {
	for i := 0; i < len(fields); i += 2 {
		s.w.Bits(fields[i], uint32(fields[i+1]))
	}
}

// start writes the type of a header.
//
// Parameters:
//   - kind: the type.
func (s *syntheticStream) start(kind int) {
	s.w = bitio.NewLittleWriter(nil)
	s.numbers(8, kind)
	for _, c := range "vorbis" {
		s.numbers(8, int(c))
	}
}

// extradata returns the three headers.
func (s *syntheticStream) extradata() []byte {
	var headers [3][]byte
	s.start(1)
	s.numbers(32, 0, 8, s.channels, 32, 48000, 32, 0, 32, 0, 32, 0, 4, s.short, 4, s.long, 1, 1)
	headers[0] = s.w.Bytes()
	s.start(3)
	s.numbers(32, 0, 32, 0, 1, 1)
	headers[1] = s.w.Bytes()
	s.start(5)
	s.setup()
	headers[2] = s.w.Bytes()
	return xiph.Join(headers)
}

// setup writes the contents of the third header.
func (s *syntheticStream) setup() {
	s.numbers(8, firstVectors+len(vectorSizes)-1)
	s.codebook(2, syntheticClasses*syntheticClasses, 0, 0, false)
	s.codebook(1, 40, 0, 0, false)
	s.codebook(3, 27, float(0.2), float(0.01), true)
	for i, dimensions := range vectorSizes {
		s.codebook(dimensions, 5+s.IntN(200), float(-0.25), float(0.03125*float64(i+1)), i%4 == 3)
	}
	s.numbers(6, 0, 16, 0) // The transforms.

	s.numbers(6, syntheticFloors-1)
	s.spectralFloor(8 + s.IntN(2))
	s.curveFloor()
	s.curveFloor()

	s.numbers(6, syntheticResidues-1)
	for kind := range syntheticResidues {
		s.residue(kind)
	}
	s.numbers(6, syntheticMappings-1)
	for i := range syntheticMappings {
		s.mapping(i)
	}
	s.numbers(6, 2*syntheticMappings-1)
	for i := range 2 * syntheticMappings {
		s.numbers(1, i&1, 32, 0, 8, i/2)
	}
	s.numbers(1, 1)
}

// float converts a number to the format of the codebooks.
//
// Parameters:
//   - v: the number.
func float(v float64) int {
	sign := 0
	if v < 0 {
		sign, v = 1<<31, -v
	}
	return sign | (788-20)<<21 | int(v*(1<<20))
}

// codebook writes a codebook with random lengths. All codes that a stream can contain have a meaning.
//
// Parameters:
//   - dimensions: the size of the vectors.
//   - entries: the number of codes.
//   - lowest, step: the values of the vectors in the format of [float], or zero if the codebook has no vectors.
//   - isSum: each value of a vector starts at the value before it.
func (s *syntheticStream) codebook(dimensions, entries, lowest, step int, isSum bool) {
	lengths := []int{0}
	for len(lengths) < entries {
		if i := s.IntN(len(lengths)); lengths[i] < 30 {
			lengths[i]++
			lengths = append(lengths, lengths[i])
		}
	}
	s.numbers(24, codebookMark, 16, dimensions, 24, entries)
	switch s.IntN(3) {
	case 0: // All codes exist.
		s.numbers(1, 0, 1, 0)
		for _, length := range lengths {
			s.numbers(5, length-1)
		}
	case 1: // A flag shows that each code exists.
		s.numbers(1, 0, 1, 1)
		for _, length := range lengths {
			s.numbers(1, 1, 5, length-1)
		}
	case 2: // The lengths are in ascending order.
		var counts [32]int
		for _, length := range lengths {
			counts[length]++
		}
		s.numbers(1, 1, 5, 0)
		for length, left := 1, entries; left > 0; length++ {
			s.numbers(widthOf(left), counts[length])
			left -= counts[length]
		}
	}
	if step == 0 {
		s.numbers(4, 0)
		return
	}
	flag := 0
	if isSum {
		flag = 1
	}
	s.numbers(4, 1, 32, lowest, 32, step, 4, 3, 1, flag)
	for range rootOf(entries, dimensions) {
		s.numbers(4, s.IntN(16))
	}
}

// spectralFloor writes a floor of type 0.
//
// Parameters:
//   - order: the number of coefficients.
func (s *syntheticStream) spectralFloor(order int) {
	s.numbers(16, 0, 8, order, 16, 48000, 16, 20+s.IntN(200), 6, 7, 8, 10, 4, 1, 8, pairCodes, 8, pairCodes)
}

// curveFloor writes a floor of type 1.
func (s *syntheticStream) curveFloor() {
	partitions := 3 + s.IntN(5)
	s.numbers(16, 1, 5, partitions)
	points := 0
	const classes = 3
	for i := range partitions {
		s.numbers(4, i%classes)
		points += i%classes + 1
	}
	for i := range classes {
		s.numbers(3, i, 2, i) // Class i has i+1 points.
		if i > 0 {
			s.numbers(8, heightCodes)
		}
		for j := range 1 << i {
			s.numbers(8, (j+1)%3/2*(heightCodes+1)) // Some points have no codebook.
		}
	}
	width := s.long - 1 - s.IntN(2)
	s.numbers(2, s.IntN(4), 4, width)
	for _, x := range s.Perm(1<<width - 1)[:points] {
		s.numbers(width, x+1)
	}
}

// residue writes the parameters of a residue.
//
// Parameters:
//   - kind: the type of the residue.
func (s *syntheticStream) residue(kind int) {
	end, size := 1<<(s.short-1), 24
	if kind == 2 {
		end *= 1 + s.IntN(2)
	}
	s.numbers(16, kind, 24, s.IntN(4), 24, end, 24, size-1, 6, syntheticClasses-1, 8, classCodes)
	const used = 4
	for range syntheticClasses {
		s.numbers(3, 1<<(used-1)-1, 1, 1, 5, 1)
	}
	for range syntheticClasses * used {
		s.numbers(8, firstVectors+s.IntN(len(vectorSizes)))
	}
}

// mapping writes a mapping.
//
// Parameters:
//   - number: the position of the mapping. It selects the floors and the residues.
func (s *syntheticStream) mapping(number int) {
	s.numbers(16, 0)
	submaps := 1 + number%2
	s.numbers(1, submaps-1)
	if submaps > 1 {
		s.numbers(4, submaps-1)
	}
	if s.channels > 1 {
		width := widthOf(s.channels - 1)
		s.numbers(1, 1, 8, 1)
		for range 2 {
			first := s.IntN(s.channels)
			s.numbers(width, first, width, (first+1)%s.channels)
		}
	} else {
		s.numbers(1, 0)
	}
	s.numbers(2, 0)
	if submaps > 1 {
		for range s.channels {
			s.numbers(4, s.IntN(submaps))
		}
	}
	for i := range submaps {
		s.numbers(8, 0, 8, (number+i)%syntheticFloors, 8, (number/2+i)%syntheticResidues)
	}
}

// packet returns a packet. Its contents are random, because all codes have a meaning. If it is too short, the decoder uses zeros
// for the rest.
func (s *syntheticStream) packet() []byte {
	s.w = bitio.NewLittleWriter(nil)
	s.numbers(1, 0, widthOf(2*syntheticMappings-1), s.IntN(2*syntheticMappings))
	for range 1 + s.IntN(30<<(s.short-6)*s.channels) {
		s.w.Bits(32, s.Uint32())
	}
	return s.w.Bytes()
}
