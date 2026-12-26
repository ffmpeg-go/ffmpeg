// Levels of packets that are not necessary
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

// Ported to Go from libavcodec/defs.h in FFmpeg 9.1.

package avcodec

// Discard tells which packets of a stream the program does not need.
type Discard int

// These are the values of [Discard].
const (
	DiscardNone          Discard = -16
	DiscardDefault       Discard = 0 // Discard packets that are not useful, such as empty packets.
	DiscardUnreferenced  Discard = 8
	DiscardBidirectional Discard = 16
	DiscardNonIntra      Discard = 24
	DiscardNonKey        Discard = 32
	DiscardAll           Discard = 48
)
