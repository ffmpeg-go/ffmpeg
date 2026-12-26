// Block operations: assembly code to move and to compare pixels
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

//go:build ffasm && goexperiment.simd

package blocks

import (
	"simd/archsimd"
	"unsafe"
)

// moveAsm160 writes a block with 16 columns that is at a full position. Refer to [moveAsm].
//
//go:noescape
func moveAsm160(dst, src unsafe.Pointer, stride, groups int)

// moveAsm161 writes a block with 16 columns that is between two columns. Refer to [moveAsm].
//
//go:noescape
func moveAsm161(dst, src unsafe.Pointer, stride, groups int)

// moveAsm162 writes a block with 16 columns that is between two rows. Refer to [moveAsm].
//
//go:noescape
func moveAsm162(dst, src unsafe.Pointer, stride, groups int)

// moveAsm163 writes a block with 16 columns that is between two columns and two rows. Refer to [moveAsm].
//
//go:noescape
func moveAsm163(dst, src unsafe.Pointer, stride, groups int)

// moveAsm80 writes a block with 8 columns that is at a full position. Refer to [moveAsm].
//
//go:noescape
func moveAsm80(dst, src unsafe.Pointer, stride, groups int)

// moveAsm81 writes a block with 8 columns that is between two columns. Refer to [moveAsm].
//
//go:noescape
func moveAsm81(dst, src unsafe.Pointer, stride, groups int)

// moveAsm82 writes a block with 8 columns that is between two rows. Refer to [moveAsm].
//
//go:noescape
func moveAsm82(dst, src unsafe.Pointer, stride, groups int)

// moveAsm83 writes a block with 8 columns that is between two columns and two rows. Refer to [moveAsm].
//
//go:noescape
func moveAsm83(dst, src unsafe.Pointer, stride, groups int)

// averageAsm160 writes the average of a block and a reference with 16 columns that is at a full position. Refer to [moveAsm].
//
//go:noescape
func averageAsm160(dst, src unsafe.Pointer, stride, groups int)

// averageAsm161 writes the average of a block and a reference with 16 columns that is between two columns. Refer to [moveAsm].
//
//go:noescape
func averageAsm161(dst, src unsafe.Pointer, stride, groups int)

// averageAsm162 writes the average of a block and a reference with 16 columns that is between two rows. Refer to [moveAsm].
//
//go:noescape
func averageAsm162(dst, src unsafe.Pointer, stride, groups int)

// averageAsm163 writes the average of a block and a reference with 16 columns that is between two columns and two rows. Refer to [moveAsm].
//
//go:noescape
func averageAsm163(dst, src unsafe.Pointer, stride, groups int)

// averageAsm80 writes the average of a block and a reference with 8 columns that is at a full position. Refer to [moveAsm].
//
//go:noescape
func averageAsm80(dst, src unsafe.Pointer, stride, groups int)

// averageAsm81 writes the average of a block and a reference with 8 columns that is between two columns. Refer to [moveAsm].
//
//go:noescape
func averageAsm81(dst, src unsafe.Pointer, stride, groups int)

// averageAsm82 writes the average of a block and a reference with 8 columns that is between two rows. Refer to [moveAsm].
//
//go:noescape
func averageAsm82(dst, src unsafe.Pointer, stride, groups int)

// averageAsm83 writes the average of a block and a reference with 8 columns that is between two columns and two rows. Refer to [moveAsm].
//
//go:noescape
func averageAsm83(dst, src unsafe.Pointer, stride, groups int)

// sadAsm160 returns the sum of the absolute differences between a block and a reference with 16 columns that is at a full position. Refer to [moveAsm].
//
//go:noescape
func sadAsm160(dst, src unsafe.Pointer, stride, groups int) int

// sadAsm161 returns the sum of the absolute differences between a block and a reference with 16 columns that is between two columns. Refer to [moveAsm].
//
//go:noescape
func sadAsm161(dst, src unsafe.Pointer, stride, groups int) int

// sadAsm162 returns the sum of the absolute differences between a block and a reference with 16 columns that is between two rows. Refer to [moveAsm].
//
//go:noescape
func sadAsm162(dst, src unsafe.Pointer, stride, groups int) int

// sadAsm163 returns the sum of the absolute differences between a block and a reference with 16 columns that is between two columns and two rows. Refer to [moveAsm].
//
//go:noescape
func sadAsm163(dst, src unsafe.Pointer, stride, groups int) int

// sadAsm80 returns the sum of the absolute differences between a block and a reference with 8 columns that is at a full position. Refer to [moveAsm].
//
//go:noescape
func sadAsm80(dst, src unsafe.Pointer, stride, groups int) int

// sadAsm81 returns the sum of the absolute differences between a block and a reference with 8 columns that is between two columns. Refer to [moveAsm].
//
//go:noescape
func sadAsm81(dst, src unsafe.Pointer, stride, groups int) int

// sadAsm82 returns the sum of the absolute differences between a block and a reference with 8 columns that is between two rows. Refer to [moveAsm].
//
//go:noescape
func sadAsm82(dst, src unsafe.Pointer, stride, groups int) int

// sadAsm83 returns the sum of the absolute differences between a block and a reference with 8 columns that is between two columns and two rows. Refer to [moveAsm].
//
//go:noescape
func sadAsm83(dst, src unsafe.Pointer, stride, groups int) int

// filterRowsAsm16 is [lowpassRows] for 16 columns. The parameter round has the bias.
//
//go:noescape
func filterRowsAsm16(dst, src unsafe.Pointer, stride, height int, order *rowOrder, round int)

// filterColumnsAsm16 is [lowpassColumns] for 16 columns. The parameter round has the bias.
//
//go:noescape
func filterColumnsAsm16(dst, src unsafe.Pointer, stride, round int)

// averageBlocksAsm16 calculates the average of two blocks with 16 columns. All bits of flip are one to round down, or zero to round up.
//
//go:noescape
func averageBlocksAsm16(dst unsafe.Pointer, dstStride int, a unsafe.Pointer, aStride int, b unsafe.Pointer, bStride, height int, flip int)

// filterRowsAsm8 is [lowpassRows] for 8 columns. The parameter round has the bias.
//
//go:noescape
func filterRowsAsm8(dst, src unsafe.Pointer, stride, height int, order *rowOrder, round int)

// filterColumnsAsm8 is [lowpassColumns] for 8 columns. The parameter round has the bias.
//
//go:noescape
func filterColumnsAsm8(dst, src unsafe.Pointer, stride, round int)

// averageBlocksAsm8 calculates the average of two blocks with 8 columns. All bits of flip are one to round down, or zero to round up.
//
//go:noescape
func averageBlocksAsm8(dst unsafe.Pointer, dstStride int, a unsafe.Pointer, aStride int, b unsafe.Pointer, bStride, height int, flip int)

type (
	// moveAsm is a function for pixels. The parameter groups is the number of groups of 16 pixels, and stride is the distance
	// between two rows of the two blocks.
	moveAsm = func(dst, src unsafe.Pointer, stride, groups int)
	// sadAsm is a function that compares pixels. It has the same parameters.
	sadAsm = func(dst, src unsafe.Pointer, stride, groups int) int
)

// The functions for blocks with 16 and 8 columns and the four positions of a reference.
var (
	moves    = [2][4]moveAsm{{moveAsm160, moveAsm161, moveAsm162, moveAsm163}, {moveAsm80, moveAsm81, moveAsm82, moveAsm83}}
	averages = [2][4]moveAsm{{averageAsm160, averageAsm161, averageAsm162, averageAsm163}, {averageAsm80, averageAsm81, averageAsm82, averageAsm83}}
	sads     = [2][4]sadAsm{{sadAsm160, sadAsm161, sadAsm162, sadAsm163}, {sadAsm80, sadAsm81, sadAsm82, sadAsm83}}
)

// first examines the size of a block and returns the address of its first pixel.
//
// Parameters:
//   - pix: the pixels.
//   - stride: the distance between two rows.
//   - width, height: the size.
func first(pix []byte, stride, width, height int) unsafe.Pointer {
	if stride < 0 || height <= 0 || len(pix) < (height-1)*stride+width {
		panic("blocks: the block is larger than its pixels")
	}
	return unsafe.Pointer(&pix[0])
}

// addMoves adds the assembly code to the tables of functions.
func addMoves() {
	ok := archsimd.X86.AVX2()
	for size, width := range []int{16, 8} {
		for position := range 4 {
			right, down := position&1, position>>1
			HalfPels[Put][size][position].Add("asm", newMoveAsm(moves[size][position], width, right, down), ok)
			HalfPels[Average][size][position].Add("asm", newMoveAsm(averages[size][position], width, right, down), ok)
		}
	}
	filterRows.Add("asm", func(dst, src []byte, stride, width, height int, round uint32) {
		if width == 16 {
			filterRowsAsm16(first(dst, 16, width, height), first(src, stride, width+1, height), stride, height, &rowOrders[0], int(15+round))
		} else {
			filterRowsAsm8(first(dst, 16, width, height), first(src, stride, width+1, height), stride, height, &rowOrders[1], int(15+round))
		}
	}, ok)
	filterColumns.Add("asm", func(dst, src []byte, stride, width int, round uint32) {
		if width == 16 {
			filterColumnsAsm16(first(dst, 16, width, width), first(src, stride, width, width+1), stride, int(15+round))
		} else {
			filterColumnsAsm8(first(dst, 16, width, width), first(src, stride, width, width+1), stride, int(15+round))
		}
	}, ok)
	averageBlock.Add("asm", func(dst []byte, dstStride int, a []byte, aStride int, b []byte, bStride, width, height int, round uint32) {
		p, q, r := first(dst, dstStride, width, height), first(a, aStride, width, height), first(b, bStride, width, height)
		if width == 16 {
			averageBlocksAsm16(p, dstStride, q, aStride, r, bStride, height, int(round)-1)
		} else {
			averageBlocksAsm8(p, dstStride, q, aStride, r, bStride, height, int(round)-1)
		}
	}, ok)
}

// newMoveAsm makes a function of a table from an assembly function. It is not inline, because the compiler does not inline
// the call of [first] when the new function is in the large function addMoves.
//
// Parameters:
//   - f: the assembly function.
//   - width: the number of columns.
//   - right, down: 1 if the function reads one more column or row of the reference.
//
//go:noinline
func newMoveAsm(f moveAsm, width, right, down int) HalfPel {
	return func(dst, src []byte, stride, height int) {
		f(first(dst, stride, width, height), first(src, stride, width+right, height+down), stride, height*width/16)
	}
}

// SADAssembly returns the assembly code for the sum of the absolute differences between a block and a reference that moves by half
// pixels. Only programs with assembly code have this function.
//
// Parameters:
//   - size, position: the indexes in [HalfPels].
//
// The result has the block, the reference, the distance between two rows and the number of rows as its parameters. SADAssembly is
// not inline for the same reason as [newMoveAsm].
//
//go:noinline
func SADAssembly(size, position int) func(a, b []byte, stride, height int) int {
	f, width, right, down := sads[size][position], 16>>size, position&1, position>>1
	return func(a, b []byte, stride, height int) int {
		return f(first(a, stride, width, height), first(b, stride, width+right, height+down), stride, height*width/16)
	}
}
