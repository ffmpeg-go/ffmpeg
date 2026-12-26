// RealVideo 4
// Copyright (c) 2007 Konstantin Shishkov
// copyright (c) 2007 Konstantin Shishkov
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

// Ported to Go from libavcodec/rv40.c and libavcodec/rv40data.h and libavcodec/rv40vlc2.h in FFmpeg 9.1.

package rv34

import (
	"slices"
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	register("rv40", "RealVideo 4.0", func(d *decoder) error {
		d.taps, d.bias, d.meansOld, d.meansNext = &quarterTaps, &quarterBias, &intraMeans, &interMeans
		d.variant = current{}
		return nil
	})
}

// current is the [variant] for RealVideo 4.
type current struct{}

// quarterTaps has the filters for one, two and three quarters of a pixel.
var quarterTaps = [4]blocks.Taps{1: {2, -10, 104, 40, -10, 2}, 2: {4, -20, 80, 80, -20, 4}, 3: {2, -10, 40, 104, -10, 2}}

// quarterBias has the rounding of the chroma for each quarter of a pixel, vertical and horizontal.
var quarterBias = [4][4]int{{0, 16, 32, 16}, {32, 28, 32, 28}, {0, 32, 16, 32}, {32, 28, 32, 28}}

// These are the quantizers of the mean values for each quantizer of a macroblock, without motion and with motion.
var (
	intraMeans = [32]uint8{
		0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 17, 18, 18, 18, 19, 19, 19, 20, 20, 20, 22, 22, 22, 22,
	}
	interMeans = [32]uint8{
		0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 20, 21, 21, 22, 23, 23, 23, 24, 24, 24, 24,
	}
)

// These are the usual sizes of the pictures. The value zero means that the size is in the stream. A negative value and one more bit give
// the index of the size.
var (
	usualWidths  = []int{160, 172, 240, 320, 352, 640, 704, 0}
	usualHeights = []int{120, 132, 144, 240, 288, 480, -8, -10, 180, 360, 576, 0}
)

// readSize reads the width or the height of the pictures. The result is false if the data is too short.
//
// Parameters:
//   - r: the data.
//   - usual: the usual sizes.
func readSize(r *bitio.Reader, usual []int) (int, bool) {
	size := usual[r.Bits(3)]
	if size < 0 {
		size = usual[int(r.Bit())-size]
	}
	if size != 0 {
		return size, true
	}
	for {
		if r.Left() < 8 {
			return 0, false
		}
		part := int(r.Bits(8))
		if size += part << 2; part != 255 {
			return size, true
		}
	}
}

// readHeader implements [variant].
func (current) readHeader(d *decoder, r *bitio.Reader) (slice, error) {
	if r.Flag() {
		return slice{}, errHeader
	}
	s := slice{picture: pictureType(r), width: d.Stream.Width, height: d.Stream.Height}
	s.quantizer = int(r.Bits(5))
	if r.Bits(2) != 0 {
		return s, errHeader
	}
	s.set = int(r.Bits(2))
	r.Skip(1)
	s.time = int(r.Bits(13))
	if s.picture == avutil.PictureI || !r.Flag() {
		var isWide, isHigh bool
		s.width, isWide = readSize(r, usualWidths)
		s.height, isHigh = readSize(r, usualHeights)
		if !isWide || !isHigh {
			return s, errHeader
		}
	}
	if err := avutil.CheckImageSize(s.width, s.height); err != nil {
		return s, err
	}
	s.start = readStart(r, (s.width+15)>>4*((s.height+15)>>4))
	return s, nil
}

// These are the numbers of the symbols and the tables in [modeCodes].
const (
	pairSymbols   = 81
	singleTables  = 90
	singleSymbols = 9
)

// modeCodes has the codes for the prediction modes.
type modeCodes struct {
	top     *bitio.VLC // The modes of 4 blocks in the first row of a slice.
	pairs   [len(neighborModes)]*bitio.VLC
	singles [singleTables]*bitio.VLC // The index is the mode above plus 10 times the mode to the left.
}

// neighborModes has the frequent modes around two adjacent blocks. Each mode has 4 bits. The lowest one is above the second block, the
// next one is above the first block, and the last one is to the left.
var neighborModes = [...]int{
	0x000, 0x100, 0x200, 0x011, 0x111, 0x211, 0x511, 0x611, 0x022, 0x122, 0x222, 0x722, 0x272, 0x227, 0x822, 0x282, 0x228, 0x112,
	0x116, 0x221,
}

// symbolLength is a symbol and the length of its code.
type symbolLength struct{ symbol, length uint8 }

// newCodes makes a table from codes in ascending order.
//
// Parameters:
//   - list: the symbols and the lengths.
func newCodes(list ...symbolLength) *bitio.VLC {
	symbols, lengths := make([]uint8, len(list)), make([]int8, len(list))
	for i, s := range list {
		symbols[i], lengths[i] = s.symbol, int8(s.length)
	}
	return bitio.MustVLC(7, bitio.CodesFromLengths(lengths, symbols))
}

// allModeCodes makes the codes when a stream uses them for the first time.
var allModeCodes = sync.OnceValue(newModeCodes)

// newModeCodes makes the codes for the prediction modes from the end of modeTables.
func newModeCodes() *modeCodes {
	c := &modeCodes{top: newCodes([]symbolLength{
		{3, 5}, {2, 5}, {7, 5}, {4, 5}, {15, 3}, {8, 4}, {1, 4}, {14, 5}, {12, 5}, {11, 6}, {6, 6}, {9, 7}, {5, 7}, {13, 7}, {10, 7}, {0, 1},
	}...)}
	data := modeTables[2*modePairs+modeStates*modeStates*modeRanks:]
	symbols, lengths := data, data[len(c.pairs)*pairSymbols:]
	for i := range c.pairs {
		list := make([]int8, pairSymbols)
		for j := range list {
			list[j] = int8(lengths[i*pairSymbols+j])
		}
		c.pairs[i] = bitio.MustVLC(9, bitio.CodesFromLengths(list, symbols[i*pairSymbols:][:pairSymbols]))
	}
	data = lengths[len(c.pairs)*pairSymbols:]
	for i := range c.singles {
		if i%10 == 9 {
			continue // There is no mode 9.
		}
		list := make([]symbolLength, singleSymbols)
		for j := range list {
			at := 2 * (i*singleSymbols + j)
			list[j] = symbolLength{data[at], data[at+1]}
		}
		c.singles[i] = newCodes(list...)
	}
	return c
}

// readModes implements [variant].
func (current) readModes(d *decoder, at int) error {
	codes := allModeCodes()
	for y := range 4 {
		row, above := d.modes[at-1:], d.modes[at-d.modeStride:]
		at += d.modeStride
		if y == 0 && d.isFirstRow {
			pattern := d.r.VLC(codes.top)
			for x := range 4 {
				row[1+x] = int8(pattern >> (3 - x) & 1 << 1)
			}
			continue
		}
		for x := 0; x < 4; x++ {
			left, b := int(row[x]), int(above[x])
			if x < 3 {
				if i := slices.Index(neighborModes[:], int(above[x+1])+b<<4+left<<8); i >= 0 {
					pair := d.r.VLC(codes.pairs[i])
					if pair < 0 {
						return errMode
					}
					row[1+x], row[2+x] = int8(pair>>4), int8(pair&15)
					x++
					continue
				}
			}
			mode := int8(0)
			switch {
			case left != unknownMode && b != unknownMode:
				if mode = int8(d.r.VLC(codes.singles[left*10+b])); mode < 0 {
					return errMode
				}
			case left == unknownMode && b < 2:
				mode = 1 - int8(d.r.Bit())
			case left == 0 || left == 2:
				mode = 2 - 2*int8(d.r.Bit())
			}
			row[1+x] = mode
		}
	}
	return nil
}

// escapeKind is the symbol that starts a change of the quantizer. The decoder does not know the change.
const escapeKind = 255

// These are the codes for the type of a macroblock. The first index is the type that is the most frequent one around it.
var (
	forwardKinds = sync.OnceValue(func() *[kindCount]*bitio.VLC {
		tables := [7]*bitio.VLC{
			newCodes([]symbolLength{{escapeKind, 7}, {11, 7}, {3, 6}, {8, 5}, {9, 4}, {2, 3}, {1, 2}, {0, 1}}...),
			newCodes([]symbolLength{{escapeKind, 7}, {3, 7}, {8, 6}, {9, 5}, {11, 4}, {0, 3}, {2, 2}, {1, 1}}...),
			newCodes([]symbolLength{{9, 3}, {8, 3}, {3, 4}, {1, 4}, {escapeKind, 5}, {0, 5}, {11, 4}, {2, 1}}...),
			newCodes([]symbolLength{{3, 2}, {2, 2}, {escapeKind, 6}, {11, 6}, {1, 5}, {0, 4}, {8, 3}, {9, 2}}...),
			newCodes([]symbolLength{{escapeKind, 7}, {11, 7}, {1, 6}, {0, 5}, {3, 4}, {9, 3}, {8, 2}, {2, 1}}...),
			newCodes([]symbolLength{{escapeKind, 7}, {11, 7}, {1, 6}, {0, 5}, {3, 4}, {8, 3}, {9, 2}, {2, 1}}...),
			newCodes([]symbolLength{{escapeKind, 7}, {3, 7}, {0, 6}, {8, 5}, {9, 4}, {1, 3}, {2, 2}, {11, 1}}...),
		}
		return selectTables(tables[:], [kindCount]int{0, 1, 2, 3, 0, 0, 2, 0, 4, 5, 0, 6})
	})
	bothKinds = sync.OnceValue(func() *[kindCount]*bitio.VLC {
		tables := [6]*bitio.VLC{
			newCodes([]symbolLength{{4, 2}, {0, 2}, {escapeKind, 5}, {10, 5}, {7, 4}, {1, 3}, {5, 2}}...),
			newCodes([]symbolLength{{escapeKind, 6}, {10, 6}, {7, 5}, {0, 4}, {4, 3}, {5, 2}, {1, 1}}...),
			newCodes([]symbolLength{{escapeKind, 6}, {0, 6}, {10, 5}, {1, 4}, {7, 3}, {5, 2}, {4, 1}}...),
			newCodes([]symbolLength{{4, 3}, {1, 3}, {escapeKind, 5}, {0, 5}, {10, 4}, {7, 3}, {5, 1}}...),
			newCodes([]symbolLength{{escapeKind, 6}, {0, 6}, {1, 5}, {10, 4}, {4, 3}, {5, 2}, {7, 1}}...),
			newCodes([]symbolLength{{escapeKind, 6}, {0, 6}, {1, 5}, {10, 4}, {4, 3}, {7, 2}, {5, 1}}...),
		}
		return selectTables(tables[:], [kindCount]int{0, 1, 0, 0, 2, 3, 0, 5, 0, 0, 4, 0})
	})
)

// selectTables returns the table for each type of macroblock.
//
// Parameters:
//   - tables: the tables.
//   - numbers: the number of the table for each type.
func selectTables(tables []*bitio.VLC, numbers [kindCount]int) *[kindCount]*bitio.VLC {
	result := new([kindCount]*bitio.VLC)
	for i, number := range numbers {
		result[i] = tables[number]
	}
	return result
}

// readKind implements [variant].
func (current) readKind(d *decoder) (kind, error) {
	if d.skipped == 0 {
		d.skipped = int(d.r.Interleaved()) + 1
		if d.skipped > d.mbWidth*d.mbHeight || d.skipped <= 0 {
			return 0, errKind
		}
	}
	if d.skipped--; d.skipped > 0 {
		return kindSkipped, nil
	}
	tables := forwardKinds()
	if d.picture == avutil.PictureB {
		tables = bothKinds()
	}
	table := tables[d.usualKind()]
	number := d.r.VLC(table)
	if number == escapeKind {
		d.r.VLC(table)
		return kindIntra4, nil
	}
	if number < 0 {
		return 0, errKind
	}
	return kind(number), nil
}

// usualKind returns the type that is the most frequent one around the macroblock.
func (d *decoder) usualKind() kind {
	at := d.index()
	if d.neighbors[above] == 0 {
		if d.neighbors[left] != 0 {
			return d.choices[at-1]
		}
		return kindIntra4
	}
	var counts [kindCount]int
	for _, n := range [4]struct{ neighbor, offset int }{
		{left, -1}, {above, -d.mbWidth}, {aboveRight, 1 - d.mbWidth}, {aboveLeft, -1 - d.mbWidth},
	} {
		if d.neighbors[n.neighbor] != 0 {
			counts[d.choices[at+n.offset]]++
		}
	}
	// If two types have the same frequency, the first one has priority.
	best := kindIntra4
	for i, count := range counts {
		if count > counts[best] {
			best = kind(i)
		}
	}
	return best
}

// split implements [variant].
func (current) split(v vector) motion {
	x, y := int(v.x), int(v.y)
	m := motion{luma: point{x >> 2, y >> 2}, lumaPart: point{x & 3, y & 3}}
	x, y = x/2, y/2
	m.chroma, m.chromaPart = point{x >> 2, y >> 2}, point{x & 3 * 2, y & 3 * 2}
	if m.chromaPart == (point{6, 6}) {
		m.chromaPart = point{4, 4} // The codec has no function for this position.
	}
	return m
}

// moveBoth implements [variant].
func (current) moveBoth(d *decoder, dst, src []byte, stride, size int, part point) {
	if part == (point{3, 3}) {
		// This position is the mean of four pixels.
		blocks.HalfPels[blocks.Put][2-size>>3][3].Best(dst, src[2*stride+2:], stride, size)
		return
	}
	blocks.Interpolator.Best(d.middle, src, stride, stride, 1, size, size+5, &d.taps[part.x])
	blocks.Interpolator.Best(dst, d.middle, stride, stride, stride, size, size, &d.taps[part.y])
}

// errNoReference shows that a B-picture has no references.
var errNoReference = picture.Invalid("B-picture without references")
