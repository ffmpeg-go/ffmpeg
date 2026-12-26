// Codes of RealVideo 6
// Copyright (c) 2007 Mike Melanson, Konstantin Shishkov
// Copyright (C) 2023 Peter Ross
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

// Ported to Go from libavcodec/rv60dec.c and libavcodec/rv60vlcs.h in FFmpeg 9.1.

package rv60

import (
	_ "embed"
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec/realvideo"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// lengths has the lengths of the codes. The sequence of the tables is in [newCodes].
//
//go:embed lengths.bin
var lengths []byte

// These are the numbers of the sets of codes for units without motion and with motion.
const (
	intraSets   = 5
	patternSets = 7
)

// The patterns of coded blocks have a set of codes for each kind of unit.
const (
	patternIntraSmall = iota // The unit has no motion and transforms of 4x4 coefficients.
	patternIntra
	patternInterSmall
	patternInter
	patternKinds
)

// codes has all codes.
type codes struct {
	// small has the pattern of a unit with 8x8 pixels.
	small [patternSets][patternKinds]*bitio.VLC
	// large has the parts of the pattern of 16x16 pixels. There is a part for each 8x8 pixels.
	large [patternSets][patternKinds][4]*bitio.VLC
	// intra and inter have the codes of the coefficients.
	intra [intraSets]realvideo.Codes
	inter [patternSets]realvideo.Codes
}

// tables makes the codes when a stream uses them for the first time.
var tables = sync.OnceValue(newCodes)

// newCodes makes all codes.
func newCodes() *codes {
	const patterns = 64
	c, l := &codes{}, realvideo.Lengths{Data: lengths}
	same := func(i int) int { return i }
	for i := range c.small {
		for j := range c.small[i] {
			c.small[i][j] = l.Next(patterns, same)
		}
		// The first kind of large unit uses the codes of the small units.
		c.large[i][0] = c.small[i]
	}
	for i := range c.large {
		for j := range c.large[i][1:] {
			for k := range c.large[i][j+1] {
				c.large[i][j+1][k] = l.Next(patterns, same)
			}
		}
	}
	for _, sets := range [][]realvideo.Codes{c.intra[:], c.inter[:]} {
		for i := range sets {
			s := &sets[i]
			s.Firsts[0], s.Firsts[1] = l.Firsts(), l.Firsts()
			s.Middles, s.Lasts, s.Remaining = l.Groups(), l.Groups(), l.Remaining()
		}
	}
	return c
}

// interSet returns the number of the set of codes for the patterns and for the coefficients of units with motion.
//
// Parameters:
//   - quantizer: the quantizer for the selection of the codes.
func interSet(quantizer int) int {
	if quantizer == 31 {
		return 0 // This is different from the earlier versions of RealVideo.
	}
	return int(realvideo.InterSets[quantizer])
}
