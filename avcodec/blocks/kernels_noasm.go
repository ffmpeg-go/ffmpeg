// Block operations: programs without assembly code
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

//go:build goexperiment.simd && (arm64 || (amd64 && !ffasm))

package blocks

// addMoves does nothing, because the program has no assembly code.
func addMoves() {}

// addTransforms does nothing, because the program has no assembly code.
func addTransforms() {}
