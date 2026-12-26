// Slices of the H.264 decoder
// Copyright (c) 2003 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/h264_slice.c in FFmpeg 9.1.

package h264

import (
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/h264tables"
)

// slice has the state of the decoder in a slice. The type is the hub of the package: the parts of the decoder add their
// functions to it.
type slice struct {
	header
	*grid
	neighbors
	cache caches

	picture    *picture
	motion     *motion // The data of the picture.
	references [2][48]reference
	quantizers *quantizers
	direct     directState

	symbols    symbols
	arithmetic arithmeticSymbols
	runs       runSymbols

	number   uint16 // The number of the slice in the picture.
	adaptive bool   // Each pair of macroblocks can be from a frame or from fields.

	// These fields are for the current macroblock.
	mb, x, y                                 int
	field                                    bool // The macroblock is from a field.
	previousSkipped, nextSkipped             bool // Only for pairs of macroblocks.
	quarters                                 [4]blockType
	lumaMode, chromaMode                     int
	codedParts                               int
	raw                                      []byte // The samples of a macroblock without compression.
	residue                                  [768]int32
	emptyBits                                uint // The number of bits in residue that have no information. Refer to [wrap].
	means                                    [3][16]int32
	hasTopLeft, hasTop, hasLeft, hasTopRight int
	topCoded, leftCoded, largeNeighbors      int

	qp         int
	chromaQP   [2]int
	lastChange int // The last change of the quantizer.

	x264Build     int  // The version of the encoder x264, or -1.
	countsAreZero bool // The stream uses a rule of the reference decoder for slices with partitions.

	painter painter
	// finishRow is called after each row of macroblocks, or pair of rows.
	finishRow func()
}

// newSlice makes the state.
func newSlice() *slice {
	s := &slice{x264Build: -1}
	s.arithmetic.slice, s.runs.slice = s, s
	for list := range s.cache.references {
		// The prediction of vectors must not use the positions at the right side of the macroblock.
		for y := 2; y <= 4; y++ {
			s.cache.references[list][y*cacheWidth] = partNotKnown
		}
	}
	return s
}

// start prepares the state for the data of a slice. The header and the references must be complete.
func (s *slice) start() error {
	shift := uint(boolInt(s.adaptive || s.structure != fullFrame))
	s.x, s.y = s.firstBlock%s.width, s.firstBlock/s.width<<shift
	if s.firstBlock<<shift >= s.width*s.height || s.y >= s.height {
		return invalid("position of a slice")
	}
	if s.structure == bottomField {
		s.y++
	}
	s.field = s.structure != fullFrame
	s.previousSkipped, s.nextSkipped = false, false
	s.lastChange = 0
	s.qp = s.startQP
	s.updateChromaQP()
	if s.pps.WeightedBipred == 2 && s.kind == bidirectionalSlice {
		s.setImplicitWeights(-1)
		if s.adaptive {
			s.setImplicitWeights(0)
			s.setImplicitWeights(1)
		}
	}
	s.startDirect()
	return nil
}

// decode reads and paints all macroblocks of the slice.
//
// Parameters:
//   - partitions: the readers for the data. Refer to [runSymbols].
//   - size: the number of bits in the unit of the slice.
func (s *slice) decode(partitions [3]*bitio.Reader, size int) error {
	if s.pps.Arithmetic {
		return s.decodeArithmetic(partitions[0], size)
	}
	return s.decodeRuns(partitions, size)
}

// decodeArithmetic is [slice.decode] for arithmetic coding.
//
// Parameters:
//   - r: the reader for the data.
//   - size: refer to [slice.decode].
func (s *slice) decodeArithmetic(r *bitio.Reader, size int) error {
	a := &s.arithmetic
	r.Align()
	// FFmpeg reads pairs of bytes before it needs them. It finds an error after more than four additional bytes.
	last := (size+7)>>3 - r.Position()>>3 + 4
	if !a.open(r.Rest()) {
		return invalid("start of the data")
	}
	table := 0
	if s.kind != intraSlice {
		table = s.contextSet + 1
	}
	a.setStates(&h264tables.ContextStart[table], max(s.qp-6*(int(s.sps.BitDepth)-8), 0))
	s.symbols = a
	for {
		if err := s.decodeUnit(); err != nil {
			return err
		}
		end := a.end()
		if a.position()>>4*2+2 > last {
			return invalid("size of the data")
		}
		if s.advance() || end {
			return nil
		}
	}
}

// decodeRuns is [slice.decode] for variable-length codes.
//
// Parameters:
//   - partitions, size: refer to [slice.decode].
func (s *slice) decodeRuns(partitions [3]*bitio.Reader, size int) error {
	r := &s.runs
	r.partitions, r.run = partitions, -1
	s.symbols = r
	for {
		if err := s.decodeUnit(); err != nil {
			return err
		}
		if s.advance() {
			return nil
		}
		if left := size - partitions[0].Position(); left <= 0 && r.run <= 0 {
			if left < 0 {
				return invalid("size of the data")
			}
			return nil
		}
	}
}

// decodeUnit decodes one macroblock, or the two macroblocks of a pair.
func (s *slice) decodeUnit() error {
	if err := s.decodeMacroblock(); err != nil || !s.adaptive {
		return err
	}
	s.y++
	err := s.decodeMacroblock()
	s.y--
	return err
}

// decodeMacroblock decodes one macroblock.
func (s *slice) decodeMacroblock() error {
	if err := s.readMacroblock(); err != nil {
		return err
	}
	s.painter.paint(s)
	return nil
}

// advance goes to the next macroblock. It returns true at the end of the picture.
func (s *slice) advance() bool {
	s.x++
	if s.x < s.width {
		return false
	}
	s.x = 0
	s.y++
	if s.adaptive || s.structure != fullFrame {
		s.y++
	}
	s.finishRow()
	if s.y >= s.height {
		return true
	}
	if s.adaptive {
		// Without data, a pair has the same type as the pair above it.
		above := s.at(s.x, s.y) - s.stride
		s.field = s.owned(above) && s.motion.types[above].has(typeField)
	}
	return false
}
