// Coefficients of RealVideo 3 and 4
// Copyright (c) 2007 Mike Melanson, Konstantin Shishkov
// copyright (c) 2007 Konstantin Shishkov
// Copyright (c) 2011 Janne Grunau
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

// Ported to Go from libavcodec/rv34.c and libavcodec/rv34data.h and libavcodec/rv34dsp.c in FFmpeg 9.1.

package rv34

import (
	_ "embed"
	"math/bits"
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/realvideo"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// lengths has the lengths of the codes for the coefficients. The sequence of the tables is in [newCodeSets].
//
//go:embed lengths.bin
var lengths []byte

// These are the numbers of the sets of codes for macroblocks without motion and with motion.
const (
	intraSets = 5
	interSets = 7
)

// codeSet has the variable-length codes that a macroblock uses.
type codeSet struct {
	patterns [2]*bitio.VLC    // The first part of the pattern of the coded blocks. The second table is for kindIntra16 and kindMixed.
	corners  [2][4]*bitio.VLC // The second part of the pattern, for 1 to 4 groups with coefficients.
	realvideo.Codes
}

// codeSets makes the sets when a stream uses them for the first time.
var codeSets = sync.OnceValue(newCodeSets)

// newCodeSets makes all sets. The sets for macroblocks without motion are first.
func newCodeSets() *[intraSets + interSets]codeSet {
	corner := func(i int) int { return i>>3&1 | i>>2&1<<1 | i>>1&1<<4 | i&1<<5 }
	pattern := func(i int) int { return realvideo.Levels(i>>4)<<4 | i&15 }

	l := realvideo.Lengths{Data: lengths}
	sets := &[intraSets + interSets]codeSet{}
	// In the file, each kind of table is together for all sets.
	add := func(sets []codeSet, wholes, firsts int) {
		for i := range sets {
			for j := range wholes {
				sets[i].patterns[j] = l.Next(3*3*3*3<<4, pattern)
			}
		}
		for i := range sets {
			for j := range 4 {
				for k := range wholes {
					sets[i].corners[k][j] = l.Next(16, corner)
				}
			}
		}
		for i := range sets {
			for j := range firsts {
				sets[i].Firsts[j] = l.Firsts()
			}
		}
		for i := range sets {
			sets[i].Middles = l.Groups()
		}
		for i := range sets {
			sets[i].Lasts = l.Groups()
		}
		for i := range sets {
			sets[i].Remaining = l.Remaining()
		}
	}
	add(sets[:intraSets], 2, 4)
	add(sets[intraSets:], 1, 2)
	return sets
}

// selectCodes returns the codes for the current slice.
//
// Parameters:
//   - hasMotion: tells if the codes are for a macroblock with motion.
func (d *decoder) selectCodes(hasMotion bool) *codeSet {
	quantizer := d.slice.quantizer
	if d.slice.set == 2 && quantizer < 19 {
		quantizer += 10
	} else if d.slice.set != 0 && quantizer < 26 {
		quantizer += 5
	}
	sets := codeSets()
	if hasMotion {
		return &sets[intraSets+int(realvideo.InterSets[quantizer])]
	}
	return &sets[realvideo.IntraSets[quantizer]]
}

// readPattern reads the pattern of the blocks with coefficients. Refer to [decoder.readMacroblock].
func (d *decoder) readPattern() int {
	table := 0
	if d.hasMeans {
		table = 1
	}
	code := max(int(d.r.VLC(d.codes.patterns[table])), 0)
	groups, chroma := code&15, code>>4
	pattern := 0
	if groups != 0 {
		corners := d.codes.corners[table][bits.OnesCount(uint(groups))-1]
		for i, shift := range [4]int{0, 2, 8, 10} {
			if groups>>(3-i)&1 != 0 {
				pattern |= max(int(d.r.VLC(corners)), 0) << shift
			}
		}
	}
	const first, second = 1 << 16, 1 << 20 // The first block of each chroma plane.
	for i := range 4 {
		switch chroma >> (6 - 2*i) & 3 {
		case 1:
			if d.r.Flag() {
				pattern |= first << i
			} else {
				pattern |= second << i
			}
		case 2:
			pattern |= (first | second) << i
		}
	}
	return pattern
}

// readBlock reads the coefficients of a block. Refer to [realvideo.Codes.ReadBlock].
//
// Parameters:
//   - block: gets the coefficients that are not zero.
//   - first, table, meanScale, lowScale, scale: refer to ReadBlock.
func (d *decoder) readBlock(block *[16]int16, first, table int, meanScale, lowScale, scale int32) bool {
	return d.codes.ReadBlock(&d.r, block[:], 4, first, table, meanScale, lowScale, scale)
}

// addBlock reads a block and adds its inverse transform to the pixels.
//
// Parameters:
//   - dst: the pixels.
//   - stride: the distance between two rows of dst.
//   - first, table, meanScale, scale: refer to [decoder.readBlock].
func (d *decoder) addBlock(dst []byte, stride, first, table int, meanScale, scale int32) {
	if d.readBlock(&d.block, first, table, meanScale, scale, scale) {
		addInverse(dst, stride, &d.block)
		return
	}
	addMean(dst, stride, int32(d.block[0]))
	d.block[0] = 0
}

// inverseRows calculates the first half of the transform.
//
// Parameters:
//   - b: the coefficients.
func inverseRows(b *[16]int16) (temp [16]int32) {
	for i := range 4 {
		temp[4*i], temp[4*i+1], temp[4*i+2], temp[4*i+3] =
			blocks.Draft4(int32(b[i]), int32(b[i+4]), int32(b[i+8]), int32(b[i+12]))
	}
	return temp
}

// addInverse adds the inverse transform of a block to the pixels, and sets the coefficients to zero.
//
// Parameters:
//   - dst: the pixels.
//   - stride: the distance between two rows of dst.
//   - b: the coefficients.
func addInverse(dst []byte, stride int, b *[16]int16) {
	const round = 1 << 9
	temp := inverseRows(b)
	*b = [16]int16{}
	for i := range 4 {
		v0, v1, v2, v3 := blocks.Draft4(temp[i], temp[4+i], temp[8+i], temp[12+i])
		row := dst[i*stride:][:4]
		row[0] = pixels.ClipUint8(int(row[0]) + int((v0+round)>>10))
		row[1] = pixels.ClipUint8(int(row[1]) + int((v1+round)>>10))
		row[2] = pixels.ClipUint8(int(row[2]) + int((v2+round)>>10))
		row[3] = pixels.ClipUint8(int(row[3]) + int((v3+round)>>10))
	}
}

// addMean adds the inverse transform of a block that has only the first coefficient.
//
// Parameters:
//   - dst, stride: refer to [addInverse].
//   - mean: the coefficient.
func addMean(dst []byte, stride int, mean int32) {
	mean = (169*mean + 1<<9) >> 10
	if mean == 0 {
		return
	}
	for i := range 4 {
		row := dst[i*stride:][:4]
		for x := range row {
			row[x] = pixels.ClipUint8(int(row[x]) + int(mean))
		}
	}
}

// inverseMeans replaces the coefficients by the mean values of the 16 blocks. The scale is 1.5 times the scale of [addInverse].
//
// Parameters:
//   - b: the coefficients.
func inverseMeans(b *[16]int16) {
	temp := inverseRows(b)
	for i := range 4 {
		v0, v1, v2, v3 := blocks.Draft4(temp[i], temp[4+i], temp[8+i], temp[12+i])
		b[4*i], b[4*i+1], b[4*i+2], b[4*i+3] = int16(3*v0>>11), int16(3*v1>>11), int16(3*v2>>11), int16(3*v3>>11)
	}
}
