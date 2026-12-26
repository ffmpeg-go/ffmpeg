// Colors of subtitles
// Copyright (c) VLC authors and VideoLAN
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

// Ported to Go from modules/codec/scte27.c in VLC 4.0 (development version).

package bitmapsub

// alphaMask selects the alpha of a color.
const alphaMask = 0xFF << 24

// toRGB converts a color to red, green and blue, from the highest to the lowest bits. The alpha is zero. The color has the matrix
// and the range of standard television (BT.601).
//
// Parameters:
//   - y, cb, cr: the color.
func toRGB(y, cb, cr byte) uint32 {
	// The numbers have 16 bits after the binary point.
	luma, blue, red := 76309*(int(y)-16)+1<<15, int(cb)-128, int(cr)-128
	channel := func(value int) uint32 { return uint32(min(max(value>>16, 0), 255)) }
	return channel(luma+104597*red)<<16 | channel(luma-53279*red-25675*blue)<<8 | channel(luma+132201*blue)
}
