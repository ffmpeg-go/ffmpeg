// Blocks of Indeo Video Interactive 4 and 5
// Copyright (c) 2009 Maxim Poliakovski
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

// Ported to Go from libavcodec/ivi.c in FFmpeg 9.1.

package indeo

import "github.com/avsuite-go/ffmpeg/avcodec/picture"

// splitVector is a motion vector with a type from [predict].
type splitVector struct{ x, y, kind int }

// movement has the motion vectors for the two references.
type movement struct{ first, second splitVector }

// split divides a motion vector into full pixels and the type.
//
// Parameters:
//   - v: the motion vector.
func (b *band) split(v vector) splitVector {
	x, y := int(v.x), int(v.y)
	return splitVector{x >> b.half, y >> b.half, y&b.half<<1 | x&b.half}
}

// block returns the part of the current buffer that starts with a block, or nil if the block is not fully in the buffer.
//
// Parameters:
//   - x, y: the position of the block.
func (b *band) block(x, y int) []int16 {
	at := y*b.stride + x
	if at+(b.blockSize-1)*b.stride+b.blockSize > len(b.current) {
		return nil
	}
	return b.current[at:]
}

// errPosition shows that a block is not in the band.
var errPosition = picture.Invalid("position of a block")

// move writes or adds the prediction of a block.
//
// Parameters:
//   - x, y: the position of the block.
//   - v: the motion vectors.
//   - isAdded: true if the function must add the prediction.
func (b *band) move(x, y int, v *movement, isAdded bool) error {
	dst, size := b.block(x, y), b.blockSize
	if dst == nil {
		return errPosition
	}
	find := func(buffer []int16, v splitVector) []int16 {
		// A block must be in the buffer with the pixels to the right and below that the type needs.
		at := (y+v.y)*b.stride + x + v.x
		end := at + (size-1+v.kind>>1)*b.stride + size + v.kind&1
		if buffer == nil || at < 0 || end > len(buffer) {
			return nil
		}
		return buffer[at:]
	}
	var first, second []int16
	if v.first.kind != noMovement {
		if first = find(b.reference, v.first); first == nil {
			return errVector
		}
	}
	if v.second.kind != noMovement {
		if second = find(b.second, v.second); second == nil {
			return errVector
		}
	}
	switch {
	case first != nil && second != nil:
		predictAverage(dst, b.stride, first, second, b.stride, size, v.first.kind, v.second.kind, isAdded)
	case first != nil:
		predict(dst, b.stride, first, b.stride, size, v.first.kind, isAdded)
	case second != nil:
		predict(dst, b.stride, second, b.stride, size, v.second.kind, isAdded)
	}
	return nil
}

// updateMovement sets the motion vectors for the blocks of a macroblock.
//
// Parameters:
//   - v: the motion vectors of the previous macroblock. A type stays the same if the unit of a motion vector is a full pixel. This
//     is the same as in the original decoder.
//   - m: the macroblock.
func (b *band) updateMovement(v *movement, m *macroblock) error {
	firstKind, secondKind := v.first.kind, v.second.kind
	v.first, v.second = b.split(m.movement), b.split(m.second)
	if b.half == 0 {
		v.first.kind, v.second.kind = firstKind, secondKind
	}
	if m.kind == backwardMacroblock {
		v.first.kind = noMovement
	}
	if m.kind != backwardMacroblock && m.kind != averageMacroblock {
		v.second.kind = noMovement
	} else if !b.contains(m.x, m.y, m.second) {
		return errVector
	}
	if !b.contains(m.x, m.y, m.movement) {
		return errVector
	}
	return nil
}

// readBlocks reads the blocks of a tile and writes the samples.
//
// Parameters:
//   - b: the band.
//   - t: the tile.
func (d *interactive) readBlocks(b *band, t *tile) error {
	mostQuantizers := 23 // Refer to matrixSet.
	if d.isFour {
		mostQuantizers = 31
	}
	v := movement{second: splitVector{kind: noMovement}}
	var first int32 // The first coefficient of the last block without a reference.
	for i := range t.macroblocks {
		m := &t.macroblocks[i]
		quantizer := min(max(b.quantizer+int(m.quantizer), 0), mostQuantizers)
		matrix, scales := b.quantizers.inter, b.quantizers.interScale
		isIntra := m.kind == intraMacroblock
		if isIntra {
			matrix, scales = b.quantizers.intra, b.quantizers.intraScale
		} else if err := b.updateMovement(&v, m); err != nil {
			return err
		}
		if scales != nil {
			quantizer = int(scales[quantizer])
		}
		pattern := m.pattern
		for y := m.y; y < m.y+b.macroblockSize; y += b.blockSize {
			for x := m.x; x < m.x+b.macroblockSize; x += b.blockSize {
				dst := b.block(x, y)
				if dst == nil {
					return errPosition
				}
				hasData := pattern&1 != 0
				pattern >>= 1
				if hasData {
					if err := d.readBlock(b, dst, matrix, int32(quantizer), isIntra, &first); err != nil {
						return err
					}
				} else if isIntra {
					b.transform.fill(dst, b.stride, first)
				}
				if !isIntra {
					if err := b.move(x, y, &v, hasData); err != nil {
						return err
					}
				}
			}
		}
	}
	d.r.Align()
	return nil
}

// readBlock reads the coefficients of a block and writes the result of the transform.
//
// Parameters:
//   - b: the band.
//   - dst: gets the samples.
//   - matrix: the matrix for the coefficients.
//   - quantizer: the factor for the matrix.
//   - isIntra: true if the block has no reference.
//   - first: the prediction of the first coefficient. The function changes it.
func (d *interactive) readBlock(b *band, dst []int16, matrix []uint16, quantizer int32, isIntra bool, first *int32) error {
	var block [64]int32
	columns := uint(0) // Bit x is one if column x has a coefficient.
	codes, runs, count := b.codes.VLC, b.runs, len(b.scan)
	for i := -1; ; {
		symbol := d.r.VLC(codes)
		if symbol == int32(runs.end) {
			if i < 0 {
				return picture.Invalid("block without coefficients")
			}
			break
		}
		if symbol < 0 {
			return picture.Invalid("code of a coefficient")
		}
		run, value := int(runs.runs[symbol]), int32(runs.values[symbol])
		if symbol == int32(runs.escape) {
			run = int(d.r.VLC(codes)) + 1
			low := d.r.VLC(codes)
			value = d.r.VLC(codes)<<6 | low
			value = int32(-(uint32(value)>>1 ^ -(uint32(value) & 1)))
		}
		if i += run; i < 0 || i >= count {
			return picture.Invalid("number of coefficients")
		}
		at := int(b.scan[i])
		if q := int32(matrix[at]) * quantizer >> 9; q > 1 {
			value *= q
			// The middle of the interval is the best value. The original decoder also changes a zero.
			if middle := (q ^ 1 - 1) >> 1; value > 0 {
				value += middle
			} else {
				value -= middle
			}
		}
		block[at] = value
		if value != 0 {
			columns |= 1 << uint(at&(b.blockSize-1))
		}
	}
	if isIntra && b.isPredicted {
		*first += block[0]
		block[0] = *first
		if *first != 0 {
			columns |= 1
		}
	}
	b.transform.apply(dst, b.stride, &block, columns)
	return nil
}
