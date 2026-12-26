// vectors that operate on amd64 and arm64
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

// Package vec has one set of vector types for amd64 and arm64. Thus one function operates on both types of processors.
//
// On amd64, the types are the types of the package archsimd with 128 and 256 bits. On arm64, a type with 256 bits contains two
// vectors with 128 bits. The package is empty if the build does not use GOEXPERIMENT=simd.
//
// Go does not have a vector package for all of these operations: the package simd cannot move bytes between elements, and the
// methods of archsimd are different for each type of processor.
package vec
