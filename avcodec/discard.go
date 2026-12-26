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

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avutil"
)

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

// discardNames has the names of the values.
var discardNames = map[string]int{
	"none": int(DiscardNone), "default": int(DiscardDefault), "noref": int(DiscardUnreferenced),
	"bidir": int(DiscardBidirectional), "nointra": int(DiscardNonIntra), "nokey": int(DiscardNonKey), "all": int(DiscardAll),
}

// ReadDiscard reads an option that has a value of [Discard].
//
// Parameters:
//   - o: the options.
//   - name: the name of the option.
func ReadDiscard(o *avutil.Options, name string) Discard {
	return Discard(o.NamedInt(name, int(DiscardDefault), math.MinInt32, math.MaxInt32, discardNames))
}
