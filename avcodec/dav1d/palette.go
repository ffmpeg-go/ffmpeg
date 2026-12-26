// dav1d, palettes
// Copyright © 2018-2021, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// The file COPYING has the licence.

// Ported to Go from src/recon_tmpl.c, src/decode.c and src/tables.c in dav1d 1.6.0.

package dav1d

import "math/bits"

// paletteOrders gives the order of the colors in a palette, with the most probable color first. Each color has 3 bits. The index
// contains the colors of the samples above, at the left, and at the top left, with 3 bits for each color.
var paletteOrders = func() (table [512]uint32) {
	for i := range table {
		above, left, corner := i>>6, i>>3&7, i&7
		var scores [8]int
		scores[above] += 2
		scores[left] += 2
		scores[corner]++
		shift := uint(0)
		for score := 5; score >= 0; score-- {
			for color, v := range scores {
				if v == score {
					table[i] |= uint32(color) << shift
					shift += 3
				}
			}
		}
	}
	return table
}()

// mergeColors merges two sorted palettes. Each color is only one time in the result.
//
// Parameters:
//   - dst: receives the colors.
//   - a, b: the palettes.
func mergeColors(dst *[16]uint16, a, b []uint16) []uint16 {
	n := 0
	for len(a) > 0 || len(b) > 0 {
		var v uint16
		if len(b) == 0 || len(a) > 0 && a[0] < b[0] {
			v, a = a[0], a[1:]
		} else {
			if len(a) > 0 && a[0] == b[0] {
				a = a[1:]
			}
			v, b = b[0], b[1:]
		}
		if n == 0 || dst[n-1] != v {
			dst[n] = v
			n++
		}
	}
	return dst[:n]
}

// readColors reads a sorted palette.
//
// Parameters:
//   - plane: 0 for luma and 1 for the first plane of chroma.
//   - size: the context for the size of the block.
func (t *tileReader) readColors(plane, size int) {
	b, r := t.block, &t.symbols
	line, x, y := t.at()
	count := r.symbol(t.model.modes.paletteSizes[plane][size][:], 6) + 2
	b.paletteSizes[plane] = uint8(count)

	// The colors of the adjacent palettes can occur again. The palette above must be in the same area of 64x64 samples.
	above := t.colors[0][x][plane][:0]
	if y&15 != 0 {
		above = above[:line.units[x].paletteSizes[plane]]
	}
	left := t.colors[1][y][plane][:t.left.units[y].paletteSizes[plane]]
	var cache [16]uint16
	var used [8]uint16
	known := 0
	for _, v := range mergeColors(&cache, left, above) {
		if known == count {
			break
		}
		if r.evenBit() {
			used[known] = v
			known++
		}
	}

	var colors [8]uint16
	if known < count {
		depth, isLuma := t.sequence.depth, number(plane == 0)
		most := 1<<uint(depth) - 1
		last := r.bits(depth)
		i := known
		colors[i] = uint16(last)
		if i++; i < count {
			length := depth - 3 + r.bits(2)
			for i < count {
				last = min(last+r.bits(length)+isLuma, most)
				colors[i] = uint16(last)
				i++
				if last+isLuma >= most {
					fill(colors[i:count], uint16(most))
					break
				}
				length = min(length, bits.Len(uint(most-last-isLuma)))
			}
		}
	}
	// Put the known colors at the correct positions.
	n, m := 0, known
	for i := range count {
		if n < known && (m >= count || used[n] <= colors[m]) {
			colors[i] = used[n]
			n++
		} else {
			colors[i] = colors[m]
			m++
		}
	}
	t.row.palettes = append(t.row.palettes, colors)
}

// readSecondColors reads the palette for the second plane of chroma. The colors are not sorted.
func (t *tileReader) readSecondColors() {
	r, depth := &t.symbols, t.sequence.depth
	var colors [8]uint16
	list := colors[:t.block.paletteSizes[1]]
	if !r.evenBit() {
		for i := range list {
			list[i] = uint16(r.bits(depth))
		}
	} else {
		length := depth - 4 + r.bits(2)
		last := r.bits(depth)
		list[0] = uint16(last)
		for i := 1; i < len(list); i++ {
			change := r.bits(length)
			if change != 0 && r.evenBit() {
				change = -change
			}
			last = (last + change) & (1<<uint(depth) - 1)
			list[i] = uint16(last)
		}
	}
	t.row.palettes = append(t.row.palettes, colors)
}

// readPalettes reads the palettes of a block.
//
// Parameters:
//   - size: the context for the size of the block.
//   - adjacent: the number of the adjacent blocks with a palette for luma.
func (t *tileReader) readPalettes(size, adjacent int) {
	b, m := t.block, &t.model.modes
	if b.mode == modeMean && t.symbols.adaptiveBit(&m.hasLumaPalette[size][adjacent]) {
		t.readColors(0, size)
		t.keepColors(0, t.row.palettes[len(t.row.palettes)-1])
	}
	if b.hasChroma && b.chromaMode == modeMean && t.symbols.adaptiveBit(&m.hasChromaPalette[number(b.paletteSizes[0] > 0)]) {
		t.readColors(1, size)
		t.readSecondColors()
		t.keepColors(1, t.row.palettes[len(t.row.palettes)-2])
	}
}

// keepColors keeps a palette for the prediction of later palettes.
//
// Parameters:
//   - plane: 0 for luma and 1 for chroma.
//   - colors: the palette.
func (t *tileReader) keepColors(plane int, colors [8]uint16) {
	_, x, y := t.at()
	for i := range t.width {
		t.colors[0][x+i][plane] = colors
	}
	for i := range t.height {
		t.colors[1][y+i][plane] = colors
	}
}

// readIndexes reads the index in the palette for each sample of a block. The order goes along diagonal lines from the top right to
// the bottom left.
//
// Parameters:
//   - plane: 0 for luma and 1 for chroma.
//   - count: the number of colors.
//   - visibleX, visibleY: the size of the part in the frame, in units of 4 samples.
//   - width, height: the size of the block, in units of 4 samples.
func (t *tileReader) readIndexes(plane, count, visibleX, visibleY, width, height int) {
	r, lists := &t.symbols, &t.model.modes.paletteIndexes[plane][count-2]
	visibleX, visibleY, width, height = 4*visibleX, 4*visibleY, 4*width, 4*height
	start := len(t.row.indexes)
	if need := start + width*height; need <= cap(t.row.indexes) {
		t.row.indexes = t.row.indexes[:need]
	} else {
		t.row.indexes = append(t.row.indexes, make([]uint8, width*height)...)
	}
	indexes := t.row.indexes[start:]
	indexes[0] = uint8(r.uniform(count))
	for line := 1; line < visibleX+visibleY-1; line++ {
		for x := min(line, visibleX-1); x >= max(0, line-visibleY+1); x-- {
			position := (line-x)*width + x
			context := 0
			var above, left, corner uint8
			switch {
			case x == 0:
				above = indexes[position-width]
				left, corner = above, above
			case x == line:
				left = indexes[position-1]
				above, corner = left, left
			default:
				above, left, corner = indexes[position-width], indexes[position-1], indexes[position-width-1]
				context = 1 + 2*number(above == left) + number(corner == above || corner == left)
			}
			order := paletteOrders[int(above)<<6|int(left)<<3|int(corner)]
			indexes[position] = uint8(order >> uint(3*r.symbol(lists[context][:], count-1)) & 7)
		}
	}
	// Continue the last column and the last row outside the frame.
	for y := range visibleY {
		row := indexes[y*width:][:width]
		fill(row[visibleX:], row[visibleX-1])
	}
	for y := visibleY; y < height; y++ {
		copy(indexes[y*width:][:width], indexes[(visibleY-1)*width:])
	}
}
