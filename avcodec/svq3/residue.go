// Coefficients of Sorenson Video 3
// Copyright (c) 2003 The FFmpeg Project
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

// Ported to Go from libavcodec/svq3.c in FFmpeg 9.1.

package svq3

import (
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// The coefficients of a macroblock are in 16 luma blocks and in 4 blocks of each chroma plane. A block has 4x4 coefficients, row
// after row.
const (
	blockSize   = 16
	chromaStart = 16 // The number of the first chroma block. The second plane starts 16 blocks later.
)

// scan is a sequence of the coefficients in the stream.
type scan struct {
	positions []uint8
	part      int  // The number of the coefficients before a code for the end.
	isShort   bool // The codes are for few coefficients.
	hasParts  bool // The block has two parts.
}

// These are the sequences.
var (
	// zigzag is for most of the blocks.
	zigzag = scan{positions: []uint8{0, 1, 4, 8, 5, 2, 3, 6, 9, 12, 13, 10, 7, 11, 14, 15}, part: 16}

	// double is for the 4x4 blocks without motion that have small quantizers.
	double = scan{
		positions: []uint8{0, 1, 2, 6, 10, 3, 7, 11, 4, 8, 5, 9, 12, 13, 14, 15}, part: 8, isShort: true, hasParts: true,
	}

	// means is for the mean values of the chroma blocks.
	means = scan{positions: []uint8{0, 1 * blockSize, 2 * blockSize, 3 * blockSize}, part: 4}
)

// runLevel is a number of zeros and the coefficient after them.
type runLevel struct{ run, level uint8 }

// runLevels has the meanings of the short codes for a [scan] with long and with short parts.
var runLevels = [2][16]runLevel{
	{{0, 0}, {0, 1}, {1, 1}, {2, 1}, {0, 2}, {3, 1}, {4, 1}, {5, 1}, {0, 3}, {1, 2}, {2, 2}, {6, 1}, {7, 1}, {8, 1}, {9, 1}, {0, 4}},
	{{0, 0}, {0, 1}, {1, 1}, {0, 2}, {2, 1}, {0, 3}, {0, 4}, {0, 5}, {3, 1}, {4, 1}, {1, 2}, {1, 3}, {0, 6}, {0, 7}, {0, 8}, {0, 9}},
}

// pair returns the number of zeros and the level for a code.
//
// Parameters:
//   - code: the code without the sign.
func (s *scan) pair(code int) (run, level int) {
	switch {
	case s == &means:
		switch {
		case code < 3:
			return 0, code
		case code == 3:
			return 1, 1
		}
		run = code & 3
		return run, (code+9)>>2 - run
	case code < 16:
		index := 0
		if s.isShort {
			index = 1
		}
		p := runLevels[index][code]
		return int(p.run), int(p.level)
	case s.isShort:
		run = code & 7
		return run, code>>3 + [8]int{8, 2, 0, 0, 0, -1, -1, -1}[run]
	default:
		run = code & 15
		return run, code>>4 + [16]int{4, 2, 2, 1, 1, 1, 1, 1, 1, 1}[run]
	}
}

// readBlock reads the coefficients of a block. The result is false if the data is not correct.
//
// Parameters:
//   - block: gets the coefficients that are not zero.
//   - index: the number of the first coefficient.
//   - s: the sequence of the coefficients.
func (d *decoder) readBlock(block []int16, index int, s *scan) bool {
	for limit := s.part; index < len(s.positions); index, limit = limit, limit+s.part {
		for code := d.r.Interleaved(); code != 0; code = d.r.Interleaved() {
			if int32(code) < 0 {
				return false
			}
			run, level := s.pair(int(code+1) >> 1)
			if index += run; index >= limit {
				return false
			}
			if code&1 == 0 {
				level = -level
			}
			block[s.positions[index]] = int16(level)
			index++
		}
		if !s.hasParts {
			break
		}
	}
	return true
}

// scales has the scale for each quantizer.
var scales = [32]uint32{
	3881, 4351, 4890, 5481, 6154, 6914, 7761, 8718, 9781, 10987, 12339, 13828, 15523, 17435, 19561, 21873,
	24552, 27656, 30847, 34870, 38807, 43747, 49103, 54683, 61694, 68745, 77615, 89113, 100253, 109366, 126635, 141533,
}

// These are the constants for the end of the transform.
const (
	scaleShift = 20
	scaleRound = 1 << (scaleShift - 1)
)

// spreadMeans calculates the mean values of the 16 luma blocks from their transform.
func (d *decoder) spreadMeans() {
	var temp [16]int32
	for i := range 4 {
		v := d.means[4*i:][:4]
		temp[4*i], temp[4*i+1], temp[4*i+2], temp[4*i+3] = blocks.Draft4(int32(v[0]), int32(v[1]), int32(v[2]), int32(v[3]))
	}
	scale := scales[d.quantizer]
	for x := range 4 {
		var v [4]int32
		v[0], v[1], v[2], v[3] = blocks.Draft4(temp[x], temp[4+x], temp[8+x], temp[12+x])
		for y, v := range v {
			// The numbers of the blocks are in units of 2x2 blocks.
			block := x&1 | y&1<<1 | x&2<<1 | y&2<<2
			d.coefficients[block*blockSize] = int16(int32(uint32(v)*scale+scaleRound) >> scaleShift)
		}
	}
}

// addBlock adds the inverse transform of a block to the pixels, and sets the coefficients to zero.
//
// Parameters:
//   - dst: the pixels.
//   - stride: the distance between two rows of dst.
//   - n: the number of the block.
//   - quantizer: the quantizer.
//   - mean: the mean value with its scale, which replaces the first coefficient.
//   - hasMean: tells if the block has a mean value. If not, the function ignores mean.
func (d *decoder) addBlock(dst []byte, stride, n, quantizer int, mean int32, hasMean bool) {
	block := (*[blockSize]int16)(d.coefficients[n*blockSize:])
	round := int32(scaleRound)
	if hasMean {
		round += 169 * mean
		block[0] = 0
	}
	for i := range 4 {
		v := block[4*i:][:4]
		a, b, c, d := blocks.Draft4(int32(v[0]), int32(v[1]), int32(v[2]), int32(v[3]))
		v[0], v[1], v[2], v[3] = int16(a), int16(b), int16(c), int16(d)
	}
	scale := int32(scales[quantizer])
	for x := range 4 {
		var v [4]int32
		v[0], v[1], v[2], v[3] = blocks.Draft4(int32(block[x]), int32(block[4+x]), int32(block[8+x]), int32(block[12+x]))
		for y, v := range v {
			p := &dst[y*stride+x]
			*p = pixels.ClipUint8(int(*p) + int((v*scale+round)>>scaleShift))
		}
	}
	*block = [blockSize]int16{}
}
