// HEVC positions of the blocks in a picture
// Copyright (C) 2012 - 2013 Guillaume Martres
// Copyright (C) 2012 - 2013 Mickael Raulet
// Copyright (C) 2012 - 2013 Gildas Cocherel
// Copyright (C) 2012 - 2013 Wassim Hamidouche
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

// Ported to Go from libavcodec/hevc/ps.c in FFmpeg 9.1.

package hevc

import (
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// scalingLists has the factors of the coefficients for the four sizes of a transform. The first three lists of a size are for
// blocks without motion, and the others are for blocks with motion. Each group has one list for each plane.
type scalingLists struct {
	factors [4][6][64]uint8
	first   [4][6]uint8 // The factors of the first coefficients of the two largest sizes.
}

// newScalingLists calculates the factors.
//
// Parameters:
//   - raw: the differences in the stream, or nil for the usual factors.
//   - chroma: the chroma format.
func newScalingLists(raw *RawScalingList, chroma int) *scalingLists {
	s := &scalingLists{}
	for size := range s.factors {
		for matrix := range s.factors[size] {
			list := &s.factors[size][matrix]
			s.first[size][matrix] = 16
			switch {
			case size == 0:
				for i := range list {
					list[i] = 16
				}
			case matrix < 3:
				*list = defaultIntraList
			default:
				*list = defaultInterList
			}
		}
	}
	if raw == nil {
		return s
	}
	for size := range s.factors {
		step := 1
		if size == 3 {
			step = 3
		}
		for matrix := 0; matrix < 6; matrix += step {
			s.read(raw, size, matrix, step)
		}
	}
	if chroma == 3 {
		for _, matrix := range []int{1, 2, 4, 5} {
			s.factors[3][matrix], s.first[3][matrix] = s.factors[2][matrix], s.first[2][matrix]
		}
	}
	return s
}

// read calculates one list from the differences in the stream.
//
// Parameters:
//   - raw: the differences.
//   - size, matrix: the list.
//   - step: the distance between two lists.
func (s *scalingLists) read(raw *RawScalingList, size, matrix, step int) {
	if !raw.PredModeFlag[size][matrix] {
		// The list is the same as a different one. If the distance is zero, it has the usual factors.
		if delta := raw.PredMatrixIDDelta[size][matrix] * step; delta > 0 && delta <= matrix {
			s.factors[size][matrix], s.first[size][matrix] = s.factors[size][matrix-delta], s.first[size][matrix-delta]
		}
		return
	}
	next := uint8(8)
	if size > 1 {
		next = uint8(raw.DcCoefMinus8[size-2][matrix] + 8)
		s.first[size][matrix] = next
	}
	side := 8
	if size == 0 {
		side = 4
	}
	order := groupScans[scanDiagonal][bits.Len(uint(side))-1]
	for i := range side * side {
		next += uint8(raw.DeltaCoeff[size][matrix][i])
		p := order.places[i]
		s.factors[size][matrix][int(p.y)*side+int(p.x)] = next
	}
}

// layout has the numbers and the tables that depend on the parameter sets.
type layout struct {
	sps    *RawSPS
	pps    *RawPPS
	format avutil.PixelFormat

	width, height  int // The size of the coded picture.
	depth          int
	chroma         int     // The chroma format.
	planes         int     // The number of planes.
	shiftX, shiftY [3]uint // The logarithms of the number of luma samples for one sample of a plane.
	blockBits      uint    // The logarithm of the size of a coding tree block.
	leastBits      uint    // The logarithm of the size of the smallest coding block.
	transformBits  [2]uint // The logarithms of the smallest and the largest transform.
	depthOffset    int     // The quantizer can be lower than zero by this number.
	quantizerMask  int     // The size of a quantizer group, less 1.
	columns, rows  int     // The number of coding tree blocks.
	unitColumns    int     // The number of units with 4x4 samples in a row.
	unitRows       int
	squareColumns  int           // The number of units with 8x8 samples in a row.
	lists          *scalingLists // It is nil if all factors are the same.
	keepsSamples   bool          // The filters do not change some blocks.

	// The stream has the coding tree blocks of a tile one after the other. An address counts the blocks in the sequence of the stream,
	// and a position counts them from left to right in the picture.
	positions  []int32 // For each address.
	addresses  []int32 // For each position.
	tiles      []int32 // The number of the tile for each position.
	columnEnds []int32 // The first luma sample after the tile, for each column of coding tree blocks.
}

// newLayout calculates the tables.
//
// Parameters:
//   - sps, pps: the parameter sets.
//   - format: the format of the samples.
func newLayout(sps *RawSPS, pps *RawPPS, format avutil.PixelFormat) (*layout, error) {
	l := &layout{
		sps: sps, pps: pps, format: format, width: sps.PicWidthInLumaSamples, height: sps.PicHeightInLumaSamples,
		depth: sps.BitDepthLumaMinus8 + 8, chroma: sps.ChromaFormatIDC, planes: 3,
		blockBits: uint(sps.log2BlockSize()), leastBits: uint(sps.Log2MinLumaCodingBlockSizeMinus3 + 3),
	}
	if !sps.hasChroma() {
		l.chroma, l.planes = 0, 1
	}
	for plane := 1; plane < 3; plane++ {
		if l.chroma == 1 || l.chroma == 2 {
			l.shiftX[plane] = 1
		}
		if l.chroma == 1 {
			l.shiftY[plane] = 1
		}
	}
	smallest := uint(sps.Log2MinLumaTransformBlockSizeMinus2 + 2)
	l.transformBits = [2]uint{smallest, smallest + uint(sps.Log2DiffMaxMinLumaTransformBlockSize)}
	l.depthOffset = 6 * (l.depth - 8)
	if pps.DiffCuQPDeltaDepth > sps.Log2DiffMaxMinLumaCodingBlockSize {
		return nil, invalid("size of a quantizer group")
	}
	l.quantizerMask = 1<<(l.blockBits-uint(pps.DiffCuQPDeltaDepth)) - 1
	l.columns, l.rows = sps.blocks()
	l.unitColumns, l.unitRows, l.squareColumns = l.width/4, l.height/4, l.width/8
	if sps.ScalingListEnabledFlag {
		var raw *RawScalingList
		if pps.ScalingListDataPresentFlag {
			raw = &pps.ScalingList
		} else if sps.ScalingListDataPresentFlag {
			raw = &sps.ScalingList
		}
		l.lists = newScalingLists(raw, l.chroma)
	}
	l.keepsSamples = pps.TransquantBypassEnabledFlag || sps.PCMEnabledFlag && sps.PCMLoopFilterDisabledFlag
	return l, l.setTiles()
}

// tileEnds returns the ends of the tiles in one direction.
//
// Parameters:
//   - size: the number of coding tree blocks.
//   - last: the number of tiles, less 1.
//   - uniform: true if the tiles have the same size.
//   - sizes: the sizes of the tiles, less 1. The stream does not have the size of the last tile.
func tileEnds(size, last int, uniform bool, sizes []int) ([]int, error) {
	ends := make([]int, last+1)
	end := 0
	for i := range last {
		if uniform {
			end = (i + 1) * size / (last + 1)
		} else {
			end += sizes[i] + 1
		}
		if ends[i] = end; end >= size {
			return nil, invalid("size of a tile")
		}
	}
	ends[last] = size
	return ends, nil
}

// setTiles makes the tables for the sequence of the coding tree blocks.
func (l *layout) setTiles() error {
	t := &l.pps.Tiles
	if t.NumColumnsMinus1 >= l.columns || t.NumRowsMinus1 >= l.rows {
		return invalid("number of tiles")
	}
	columns, err := tileEnds(l.columns, t.NumColumnsMinus1, t.UniformSpacingFlag, t.ColumnWidthMinus1[:])
	if err != nil {
		return err
	}
	rows, err := tileEnds(l.rows, t.NumRowsMinus1, t.UniformSpacingFlag, t.RowHeightMinus1[:])
	if err != nil {
		return err
	}
	count := l.columns * l.rows
	l.positions, l.addresses, l.tiles = make([]int32, 0, count), make([]int32, count), make([]int32, count)
	l.columnEnds = make([]int32, l.columns)
	top, tile := 0, int32(0)
	for _, bottom := range rows {
		left := 0
		for _, right := range columns {
			for y := top; y < bottom; y++ {
				for x := left; x < right; x++ {
					position := y*l.columns + x
					l.addresses[position], l.tiles[position] = int32(len(l.positions)), tile
					l.positions = append(l.positions, int32(position))
					l.columnEnds[x] = int32(min(right<<l.blockBits, l.width))
				}
			}
			left = right
			tile++
		}
		top = bottom
	}
	return nil
}

// planeSize returns the size of a plane in samples.
//
// Parameters:
//   - plane: the plane.
func (l *layout) planeSize(plane int) (width, height int) {
	return l.width >> l.shiftX[plane], l.height >> l.shiftY[plane]
}
