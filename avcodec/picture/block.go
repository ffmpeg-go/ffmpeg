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

package picture

// BlockSize is the number of rows and columns in the blocks of the simplest codecs.
const BlockSize = 4

// Value is the type of a pixel that is one number.
type Value interface{ uint8 | uint16 | uint32 }

// Block has the pixels of a small block, from left to right and from top to bottom.
type Block[T Value] [BlockSize * BlockSize]T

// Fill gives all pixels of the block one color.
//
// Parameters:
//   - color: the color.
func (b *Block[T]) Fill(color T) {
	for i := range b {
		b[i] = color
	}
}

// Put writes the block to a picture.
//
// Parameters:
//   - dst: the picture, from the first pixel of the block.
//   - stride: the number of pixels from one row to the next row.
func (b *Block[T]) Put(dst []T, stride int) {
	*(*[BlockSize]T)(dst) = [BlockSize]T(b[0:])
	*(*[BlockSize]T)(dst[stride:]) = [BlockSize]T(b[BlockSize:])
	*(*[BlockSize]T)(dst[2*stride:]) = [BlockSize]T(b[2*BlockSize:])
	*(*[BlockSize]T)(dst[3*stride:]) = [BlockSize]T(b[3*BlockSize:])
}

// Get reads the block from a picture. The parameters are the same as for [Block.Put].
func (b *Block[T]) Get(src []T, stride int) {
	for y := range BlockSize {
		*(*[BlockSize]T)(b[y*BlockSize:]) = [BlockSize]T(src[y*stride:])
	}
}
