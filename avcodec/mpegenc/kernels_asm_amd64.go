// MPEG-1, MPEG-2 and MPEG-4 encoders: assembly code for the quantizer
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

package mpegenc

import (
	"simd/archsimd"

	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
)

// quantizeAllAsm is [quantizeAll] in assembly.
//
//go:noescape
func quantizeAllAsm(b *block, factors *[64]int32, bias int64, ranks *[64]uint8) (rank, all int)

// addAssembly adds the assembly code to the tables of functions.
func addAssembly() {
	ok := archsimd.X86.AVX2()
	for size := range halfSADs {
		for position := range halfSADs[size] {
			halfSADs[size][position].Add("asm", blocks.SADAssembly(size, position), ok)
		}
	}
	sad16.Add("asm", blocks.SADAssembly(0, 0), ok)
	sad8.Add("asm", blocks.SADAssembly(1, 0), ok)
	quantizeLevels.Add("asm", quantizeAllAsm, ok)
}
