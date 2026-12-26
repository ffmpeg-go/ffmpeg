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
	"fmt"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	maxDimensions = 16
	maxEntries    = 1 << 16
	codebookMark  = 0x564342 // The start of each codebook.
	tableSize     = 9        // The size of an index into the first level of the code tables.
)

// setup contains the data of the third header.
type setup struct {
	codebooks []codebook
	floors    []floor
	residues  []*residue
	mappings  []mapping
	modes     []mode
}

// codebook is a table of codes. The codes can select vectors.
type codebook struct {
	dimensions int
	codes      *bitio.VLC
	vectors    []float32 // It is empty if the codebook has no vectors.
}

// mapping tells which floors and residues the channels use.
type mapping struct {
	couplings []coupling
	submaps   []submap
	submapOf  []uint8 // The submap of each channel.
	positions []int   // The position of each channel in the buffer for the residues.
}

// coupling is a pair of channels. The stream has their magnitude and their angle.
type coupling struct{ magnitude, angle int }

// submap is a group of channels.
type submap struct {
	floor    floor
	residue  *residue
	first    int // The position of its first channel in the buffer for the residues.
	channels int
}

// mode is the type of a block.
type mode struct {
	size    int // 1 for a long block and 0 for a short block.
	mapping *mapping
}

// widthOf returns the number of bits that a number needs.
//
// Parameters:
//   - v: the number.
func widthOf(v int) int { return bits.Len(uint(v)) }

// setupReader reads the third header.
type setupReader struct {
	bitio.LittleReader
	*setup
	format *format
}

// newSetup reads the third header.
//
// Parameters:
//   - header: the header.
//   - f: the data of the first header.
func newSetup(header []byte, f *format) (*setup, error) {
	r := &setupReader{bitio.NewLittleReader(header), &setup{}, f}
	if r.Skip(7 * 8); string(header[1:7]) != "vorbis" {
		return nil, incorrect("setup header")
	}
	for _, part := range []func() error{r.readCodebooks, r.readTransforms, r.readFloors, r.readResidues, r.readMappings, r.readModes} {
		if err := part(); err != nil {
			return nil, err
		}
	}
	if !r.Flag() {
		return nil, incorrect("end of the setup header")
	}
	return r.setup, nil
}

// incorrect returns the error for a part of the header.
//
// Parameters:
//   - part: the name of the part.
func incorrect(part string) error {
	return fmt.Errorf("the %s of the Vorbis stream is not correct: %w", part, avutil.ErrInvalidData)
}

// index reads the index of an item.
//
// Parameters:
//   - n: the number of bits.
//   - count: the number of items.
func (r *setupReader) index(n, count int) (int, error) {
	i := int(r.Bits(n))
	if i >= count {
		return 0, incorrect("index")
	}
	return i, nil
}

// readCodebooks reads all codebooks.
func (r *setupReader) readCodebooks() error {
	r.codebooks = make([]codebook, r.Bits(8)+1)
	for i := range r.codebooks {
		b, err := r.readCodebook()
		if err == nil && r.Left() < 0 {
			err = incorrect("codebook")
		}
		if err != nil {
			return err
		}
		r.codebooks[i] = b
	}
	return nil
}

// readCodebook reads one codebook.
func (r *setupReader) readCodebook() (codebook, error) {
	var b codebook
	if r.Bits(24) != codebookMark {
		return b, incorrect("start of a codebook")
	}
	b.dimensions = int(uint8(r.Bits(16))) // FFmpeg also ignores the high bits.
	entries := int(r.Bits(24))
	if b.dimensions == 0 || b.dimensions > maxDimensions || entries > maxEntries {
		return b, incorrect("size of a codebook")
	}
	lengths, err := r.readLengths(entries)
	if err != nil {
		return b, err
	}
	switch r.Bits(4) {
	case 0:
	case 1:
		if lengths, err = r.readVectors(&b, lengths); err != nil {
			return b, err
		}
	default:
		return b, incorrect("type of a codebook")
	}
	codes, err := assignCodes(lengths)
	if err != nil {
		return b, err
	}
	b.codes, err = bitio.NewLittleVLC(tableSize, bitio.Codes(lengths, codes))
	return b, err
}

// readLengths reads the lengths of the codes. Zero shows that a code does not exist.
//
// Parameters:
//   - entries: the number of codes.
func (r *setupReader) readLengths(entries int) ([]uint8, error) {
	lengths := make([]uint8, entries)
	if isOrdered := r.Flag(); !isOrdered {
		isSparse := r.Flag()
		for i := range lengths {
			if !isSparse || r.Flag() {
				lengths[i] = uint8(r.Bits(5) + 1)
			}
		}
		return lengths, nil
	}
	// The stream has the number of codes for each length.
	rest := lengths
	for length := uint8(r.Bits(5) + 1); len(rest) > 0 && length <= 32; length++ {
		count := int(r.Bits(widthOf(len(rest))))
		if count > len(rest) {
			return nil, incorrect("number of codes")
		}
		for i := range rest[:count] {
			rest[i] = length
		}
		rest = rest[count:]
	}
	return lengths, nil
}

// readFloat reads a number with a mantissa of 21 bits and an exponent of 10 bits.
func (r *setupReader) readFloat() float32 {
	v := r.Bits(32)
	mantissa := float64(v & 0x1fffff)
	if v>>31 != 0 {
		mantissa = -mantissa
	}
	return float32(math.Ldexp(mantissa, int(v>>21&0x3ff)-788))
}

// readVectors reads the vectors of a codebook. The result contains only the lengths of the codes that exist.
//
// Parameters:
//   - b: the codebook.
//   - lengths: the lengths of the codes.
func (r *setupReader) readVectors(b *codebook, lengths []uint8) ([]uint8, error) {
	lowest, step := r.readFloat(), r.readFloat()
	width, isSum := int(r.Bits(4)+1), r.Flag()
	if math.IsInf(float64(lowest), 0) || math.IsInf(float64(step), 0) {
		return nil, incorrect("range of a codebook")
	}
	values := make([]float32, rootOf(len(lengths), b.dimensions))
	for i := range values {
		values[i] = float32(float32(r.Bits(width))*step) + lowest
	}
	var existing []uint8
	for i, length := range lengths {
		if length == 0 {
			continue
		}
		existing = append(existing, length)
		last, position := float32(0), i
		for range b.dimensions {
			v := values[position%len(values)] + last
			b.vectors = append(b.vectors, v)
			if isSum {
				last = v
			}
			position /= len(values)
		}
	}
	return existing, nil
}

// readTransforms ignores a part of the header that the standard does not use.
func (r *setupReader) readTransforms() error {
	for range r.Bits(6) + 1 {
		if r.Bits(16) != 0 {
			return incorrect("time domain transform")
		}
	}
	return nil
}

// readFloors reads the parameters of the floors.
func (r *setupReader) readFloors() error {
	for range r.Bits(6) + 1 {
		var f floor
		var err error
		switch r.Bits(16) {
		case 0:
			f, err = r.readSpectralFloor()
		case 1:
			f, err = r.readCurveFloor()
		default:
			err = incorrect("type of a floor")
		}
		if err != nil {
			return err
		}
		r.floors = append(r.floors, f)
	}
	return nil
}

// readMappings reads the mappings.
func (r *setupReader) readMappings() error {
	channels := r.format.channels
	r.mappings = make([]mapping, r.Bits(6)+1)
	for i := range r.mappings {
		m := &r.mappings[i]
		if r.Bits(16) != 0 {
			return incorrect("type of a mapping")
		}
		submaps := 1
		if r.Flag() {
			submaps = int(r.Bits(4)) + 1
		}
		if r.Flag() {
			m.couplings = make([]coupling, r.Bits(8)+1)
			if channels < 2 {
				return incorrect("coupling")
			}
			for j := range m.couplings {
				var errs [2]error
				c := &m.couplings[j]
				c.magnitude, errs[0] = r.index(widthOf(channels-1), channels)
				c.angle, errs[1] = r.index(widthOf(channels-1), channels)
				if errs != [2]error{} {
					return incorrect("coupling")
				}
			}
		}
		if r.Bits(2) != 0 {
			return incorrect("mapping")
		}
		m.submapOf = make([]uint8, channels)
		if submaps > 1 {
			for j := range m.submapOf {
				if m.submapOf[j] = uint8(r.Bits(4)); int(m.submapOf[j]) >= submaps {
					return incorrect("submap")
				}
			}
		}
		m.positions = make([]int, channels)
		position := 0
		for j := range submaps {
			r.Skip(8)
			floor, err := r.index(8, len(r.floors))
			if err != nil {
				return err
			}
			residue, err := r.index(8, len(r.residues))
			if err != nil {
				return err
			}
			s := submap{r.floors[floor], r.residues[residue], position, 0}
			for channel, number := range m.submapOf {
				if int(number) == j {
					m.positions[channel] = position
					position++
				}
			}
			s.channels = position - s.first
			m.submaps = append(m.submaps, s)
		}
	}
	return nil
}

// readModes reads the modes.
func (r *setupReader) readModes() error {
	r.modes = make([]mode, r.Bits(6)+1)
	for i := range r.modes {
		r.modes[i].size = int(r.Bits(1))
		r.Skip(2 * 16) // The types of the window and of the transform. As FFmpeg, ignore incorrect types.
		number, err := r.index(8, len(r.mappings))
		if err != nil {
			return err
		}
		r.modes[i].mapping = &r.mappings[number]
	}
	return nil
}
