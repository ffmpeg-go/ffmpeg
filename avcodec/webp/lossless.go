// This file decodes the entropy codes of lossless WebP pictures.
// Copyright (c) 2013 Aneesh Dogra <aneesh@sugarlabs.org>
// Copyright (c) 2013 Justin Ruggles <justin.ruggles@gmail.com>
// Copyright (c) 2020 Pexeso Inc.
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

// Ported to Go from libavcodec/webp.c in FFmpeg 9.1.

package webp

import (
	"math/bits"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// A pixel is a number. In memory, the sequence of its bytes is alpha, red, green and blue, as in the pixel format argb.
const (
	redShift   = 8
	greenShift = 16
	blueShift  = 24
)

// image is a lossless picture, or the data of a transform in the form of a picture.
type image struct {
	width, height int
	pixels        []uint32
}

// row returns the pixels of a row.
//
// Parameters:
//   - y: the number of the row.
func (p *image) row(y int) []uint32 { return p.pixels[y*p.width:][:p.width] }

// tiles has one pixel for each square block of a larger picture.
type tiles struct {
	image
	shift int // The size of a block is 1 << shift.
}

// lossless decodes pictures without a loss.
type lossless struct {
	r          *bitio.LittleReader
	pixels     []uint32 // The memory for the primary picture.
	transforms []transform
}

// readLossless reads a chunk with a lossless picture.
//
// Parameters:
//   - data: the chunk.
func (c *contents) readLossless(data []byte) (*avutil.Frame, error) {
	const signature, sizeBits = 0x2F, 14
	r := bitio.NewLittleReader(data)
	if r.Bits(8) != signature {
		return nil, picture.Invalid("signature")
	}
	width, height := int(r.Bits(sizeBits))+1, int(r.Bits(sizeBits))+1
	if err := c.SetSize(width, height); err != nil {
		return nil, err
	}
	r.Skip(1) // The picture has transparent pixels. This is only a hint.
	if r.Bits(3) != 0 {
		return nil, picture.Invalid("version")
	}
	p, err := c.lossless.decode(&r, width, height)
	if err != nil {
		return nil, err
	}
	c.Stream.PixelFormat = avutil.PixelFormatARGB
	f, err := c.NewFrame()
	if err != nil {
		return nil, err
	}
	for y := range height {
		copy(avutil.View[uint32](picture.Row(f, 0, y)), p.row(y))
	}
	f.Key, f.Picture = true, avutil.PictureI
	return f, nil
}

// decode decodes a picture without its header. The next call uses the memory of the result again.
//
// Parameters:
//   - r: the data.
//   - width, height: the size of the picture.
func (l *lossless) decode(r *bitio.LittleReader, width, height int) (*image, error) {
	l.r, l.transforms = r, l.transforms[:0]
	reduced := width // The number of columns after the palette puts more than one pixel in a column.
	for used := uint32(0); r.Flag(); {
		kind := r.Bits(2)
		if used>>kind&1 != 0 {
			return nil, picture.Invalid("second transform with the same type")
		}
		used |= 1 << kind
		t, err := l.readTransform(transformKind(kind), &reduced, height)
		if err != nil {
			return nil, err
		}
		l.transforms = append(l.transforms, t)
	}
	if size := width * height; cap(l.pixels) < size {
		l.pixels = make([]uint32, size)
	}
	p := &image{reduced, height, l.pixels[:reduced*height]}
	if err := l.readImage(p, true); err != nil {
		return nil, err
	}
	for _, t := range slices.Backward(l.transforms) {
		if err := t.undo(p); err != nil {
			return nil, err
		}
	}
	return p, nil
}

// readTiles reads the size of the blocks and then one pixel for each block.
//
// Parameters:
//   - width, height: the size of the larger picture.
func (l *lossless) readTiles(width, height int) (tiles, error) {
	shift := int(l.r.Bits(3)) + 2
	width, height = (width+1<<shift-1)>>shift, (height+1<<shift-1)>>shift
	t := tiles{image{width, height, make([]uint32, width*height)}, shift}
	return t, l.readImage(&t.image, false)
}

// These are the numbers of symbols in the codes.
const (
	literals  = 256
	lengths   = 24
	distances = 40
)

// group has the codes for the parts of a pixel. The code for green also has symbols for copies and for the cache.
type group struct{ green, red, blue, alpha, distance code }

// code is a prefix code.
type code struct {
	table   *bitio.VLC // It is nil if there are only one or two symbols.
	symbols [2]uint16
	bits    int // The number of bits for the index of the symbol: 0 or 1.
}

// read reads a symbol. The result is -1 if the code does not exist.
//
// Parameters:
//   - r: the data.
func (c *code) read(r *bitio.LittleReader) int {
	symbol, length := c.find(r.Window())
	r.Skip(length)
	return int(symbol)
}

// find returns the first symbol in a window, and its number of bits. The largest number is 15.
//
// Parameters:
//   - window: the bits from the reader.
func (c *code) find(window uint64) (symbol int32, length int) {
	if c.table == nil {
		return int32(c.symbols[window&uint64(c.bits)&1]), c.bits
	}
	return c.table.FindLittle(window)
}

// newCode makes a code from the number of bits for each symbol.
//
// Parameters:
//   - sizes: the numbers of bits. Zero shows that the symbol does not occur.
func newCode(sizes []uint8) (c code, err error) {
	const longest = 15
	var starts [longest + 2]int // For each number of bits, the index of the first symbol in the sorted list.
	for _, size := range sizes {
		if size > 0 {
			starts[size+1]++
		}
	}
	counts := slices.Clone(starts[2:])
	for i := 1; i < len(starts); i++ {
		starts[i] += starts[i-1]
	}
	symbols := make([]uint16, starts[longest+1])
	for symbol, size := range sizes {
		if size > 0 {
			symbols[starts[size]] = uint16(symbol)
			starts[size]++
		}
	}
	switch len(symbols) {
	case 0:
		return code{}, picture.Invalid("code without symbols")
	case 1:
		return code{symbols: [2]uint16{symbols[0]}}, nil
	}
	if c.table, err = bitio.NewSwappedVLC(8, bitio.CodesFromCounts(counts, symbols)); err != nil {
		return code{}, picture.Invalid("prefix code")
	}
	return c, nil
}

// sizeOrder is the sequence of the lengths for the code that contains the lengths of the other codes.
var sizeOrder = [19]uint8{17, 18, 0, 1, 2, 3, 4, 5, 16, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}

// readCode reads a code.
//
// Parameters:
//   - symbols: the number of symbols.
func (l *lossless) readCode(symbols int) (code, error) {
	r := l.r
	if r.Flag() { // The code has one or two symbols.
		c := code{bits: int(r.Bits(1))}
		width := 1
		if r.Flag() {
			width = 8
		}
		if c.symbols[0] = uint16(r.Bits(width)); c.bits != 0 {
			c.symbols[1] = uint16(r.Bits(8))
		}
		return c, nil
	}

	var first [len(sizeOrder)]uint8
	for _, i := range sizeOrder[:4+r.Bits(4)] {
		first[i] = uint8(r.Bits(3))
	}
	count := symbols // The largest number of symbols of the first code.
	if r.Flag() {
		if count = 2 + int(r.Bits(2+2*int(r.Bits(3)))); count > symbols {
			return code{}, picture.Invalid("number of symbols")
		}
	}
	c, err := newCode(first[:])
	if err != nil {
		return code{}, err
	}
	sizes, last := make([]uint8, 0, symbols), uint8(8)
	for ; count > 0 && len(sizes) < symbols; count-- {
		value, repeat := uint8(0), 1
		switch v := c.read(r); v {
		case -1:
			return code{}, picture.Invalid("length of a code")
		case 16:
			value, repeat = last, 3+int(r.Bits(2))
		case 17:
			repeat = 3 + int(r.Bits(3))
		case 18:
			repeat = 11 + int(r.Bits(7))
		default:
			if value = uint8(v); v != 0 {
				last = value
			}
		}
		if len(sizes)+repeat > symbols {
			return code{}, picture.Invalid("number of lengths")
		}
		for range repeat {
			sizes = append(sizes, value)
		}
	}
	return newCode(sizes)
}

// cache has the last pixels with different values. Its size is a power of two, or zero.
type cache struct {
	pixels []uint32
	shift  int
}

// add adds pixels.
//
// Parameters:
//   - pixels: the pixels.
func (c *cache) add(pixels []uint32) {
	if len(c.pixels) == 0 {
		return
	}
	for _, v := range pixels {
		c.pixels[bits.ReverseBytes32(v)*0x1E35A7BD>>c.shift] = v
	}
}

// readImage reads the codes and the pixels.
//
// Parameters:
//   - p: gets the pixels.
//   - isPrimary: the picture can have different codes for different blocks.
func (l *lossless) readImage(p *image, isPrimary bool) error {
	r := l.r
	var recent cache
	if r.Flag() {
		size := int(r.Bits(4))
		if size < 1 || size > 11 {
			return picture.Invalid("size of the cache")
		}
		recent = cache{make([]uint32, 1<<size), 32 - size}
	}
	blocks, count := tiles{image{1, 1, []uint32{0}}, 31}, 1 // All pixels use the first group.
	if isPrimary && r.Flag() {
		var err error
		if blocks, err = l.readTiles(p.width, p.height); err != nil {
			return err
		}
		for i, v := range blocks.pixels {
			v = bits.ReverseBytes32(v) >> 8 & 0xFFFF // The red and green values are the number of the group.
			blocks.pixels[i] = v
			count = max(count, int(v)+1)
		}
	}
	groups := make([]group, count)
	for i := range groups {
		g := &groups[i]
		for j, c := range []*code{&g.green, &g.red, &g.blue, &g.alpha, &g.distance} {
			var err error
			if *c, err = l.readCode([]int{literals + lengths + len(recent.pixels), literals, literals, literals, distances}[j]); err != nil {
				return err
			}
		}
	}
	return l.readPixels(p, &blocks, groups, &recent)
}

// readPixels reads the pixels of a picture.
//
// Parameters:
//   - p: gets the pixels.
//   - blocks: the number of the group for each block.
//   - groups: the codes.
//   - recent: the cache.
func (l *lossless) readPixels(p *image, blocks *tiles, groups []group, recent *cache) error {
	r, x, y := l.r, 0, 0
	for at := 0; at < len(p.pixels); {
		if r.Left() < 0 {
			return picture.Invalid("end of the data")
		}
		g := &groups[blocks.pixels[y>>blocks.shift*blocks.width+x>>blocks.shift]]
		window, count := r.Window(), 1
		symbol, used := g.green.find(window)
		switch v := int(symbol); {
		case v < literals:
			// The window has sufficient bits for three symbols.
			red, size := g.red.find(window >> used)
			used += size
			blue, size := g.blue.find(window >> used)
			r.Skip(used + size)
			alpha := g.alpha.read(r)
			p.pixels[at] = uint32(uint8(v))<<greenShift | uint32(uint8(red))<<redShift | uint32(blue)<<blueShift | uint32(uint8(alpha))
			recent.add(p.pixels[at:][:1])
		case v < literals+lengths:
			r.Skip(used)
			count = l.readNumber(v - literals)
			code := g.distance.read(r)
			if code < 0 || code >= distances {
				return picture.Invalid("distance")
			}
			from := at - nearby(l.readNumber(code), p.width)
			if from < 0 { // As in FFmpeg, a position before the start becomes a position in the first row.
				from = (from%p.width + p.width) % p.width
			}
			if from >= at {
				return picture.Invalid("distance")
			}
			count = min(count, len(p.pixels)-at)
			for i := range count { // The two parts can overlap.
				p.pixels[at+i] = p.pixels[from+i]
			}
			recent.add(p.pixels[at:][:count])
		case v-literals-lengths < len(recent.pixels):
			r.Skip(used)
			p.pixels[at] = recent.pixels[v-literals-lengths]
		default:
			return picture.Invalid("position in the cache")
		}
		at += count
		for x += count; x >= p.width; x -= p.width {
			y++
		}
	}
	return nil
}

// readNumber reads the remaining bits of a length or a distance.
//
// Parameters:
//   - prefix: the symbol, which has the size of the number and its first bits.
func (l *lossless) readNumber(prefix int) int {
	if prefix < 4 {
		return prefix + 1
	}
	extra := (prefix - 2) >> 1
	return (2+prefix&1)<<extra + int(l.r.Bits(extra)) + 1
}

// offsets has the positions of the nearest pixels in the first distances: the number of columns to the left, and the number of rows above.
var offsets = [120][2]int8{
	{0, 1}, {1, 0}, {1, 1}, {-1, 1}, {0, 2}, {2, 0}, {1, 2}, {-1, 2}, {2, 1}, {-2, 1}, {2, 2}, {-2, 2},
	{0, 3}, {3, 0}, {1, 3}, {-1, 3}, {3, 1}, {-3, 1}, {2, 3}, {-2, 3}, {3, 2}, {-3, 2}, {0, 4}, {4, 0},
	{1, 4}, {-1, 4}, {4, 1}, {-4, 1}, {3, 3}, {-3, 3}, {2, 4}, {-2, 4}, {4, 2}, {-4, 2}, {0, 5}, {3, 4},
	{-3, 4}, {4, 3}, {-4, 3}, {5, 0}, {1, 5}, {-1, 5}, {5, 1}, {-5, 1}, {2, 5}, {-2, 5}, {5, 2}, {-5, 2},
	{4, 4}, {-4, 4}, {3, 5}, {-3, 5}, {5, 3}, {-5, 3}, {0, 6}, {6, 0}, {1, 6}, {-1, 6}, {6, 1}, {-6, 1},
	{2, 6}, {-2, 6}, {6, 2}, {-6, 2}, {4, 5}, {-4, 5}, {5, 4}, {-5, 4}, {3, 6}, {-3, 6}, {6, 3}, {-6, 3},
	{0, 7}, {7, 0}, {1, 7}, {-1, 7}, {5, 5}, {-5, 5}, {7, 1}, {-7, 1}, {4, 6}, {-4, 6}, {6, 4}, {-6, 4},
	{2, 7}, {-2, 7}, {7, 2}, {-7, 2}, {3, 7}, {-3, 7}, {7, 3}, {-7, 3}, {5, 6}, {-5, 6}, {6, 5}, {-6, 5},
	{8, 0}, {4, 7}, {-4, 7}, {7, 4}, {-7, 4}, {8, 1}, {8, 2}, {6, 6}, {-6, 6}, {8, 3}, {5, 7}, {-5, 7},
	{7, 5}, {-7, 5}, {8, 4}, {6, 7}, {-6, 7}, {7, 6}, {-7, 6}, {8, 5}, {7, 7}, {-7, 7}, {8, 6}, {8, 7},
}

// nearby converts the number of a distance to a number of pixels. The first numbers are for the pixels that are near in two dimensions.
//
// Parameters:
//   - distance: the number.
//   - width: the number of columns.
func nearby(distance, width int) int {
	if distance > len(offsets) {
		return distance - len(offsets)
	}
	o := offsets[distance-1]
	return max(1, int(o[0])+int(o[1])*width)
}
