// conversion of the values in a row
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

package picture

import "github.com/avsuite-go/ffmpeg/internal/kernel"

// The functions that convert a row have versions with vectors.
var (
	// widen converts values with 8 bits to values with 16 bits. The slices have the same length.
	widen = kernel.New(convertRow[uint16, uint8])
	// narrow converts values with 16 bits to values with 8 bits. The values must be smaller than 256.
	narrow = kernel.New(convertRow[uint8, uint16])
)

// convertRow changes the type of the values in a row.
//
// Parameters:
//   - dst: receives the values.
//   - src: the values. It has the length of dst.
func convertRow[D, S uint8 | uint16](dst []D, src []S) {
	for i, v := range src[:len(dst)] {
		dst[i] = D(v)
	}
}
