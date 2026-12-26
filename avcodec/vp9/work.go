// Decoding of the tiles for VP9
// Copyright (C) 2013 Ronald S. Bultje <rsbultje gmail com>
// Copyright (C) 2013 Clément Bœsch <u pkh me>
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

// Ported to Go from libavcodec/vp9.c in FFmpeg 9.1.

package vp9

// frameModel has the probabilities of one frame.
type frameModel struct {
	probabilities
	tokens tokenProbabilities
}

// keep keeps the probabilities for subsequent frames without a change.
//
// Parameters:
//   - m: the output.
//   - transform: the sizes of the transforms in the frame. Refer to [header].
func (f *frameModel) keep(m *model, transform int) {
	m.probabilities = f.probabilities
	for size := range min(transform, transform32) + 1 {
		for plane := range f.tokens[size] {
			for inter := range f.tokens[size][plane] {
				for band := range f.tokens[size][plane][inter] {
					for context := range contextsOf(band) {
						copy(m.coefficients[size][plane][inter][band][context][:], f.tokens[size][plane][inter][band][context][:])
					}
				}
			}
		}
	}
}

// work has the data of the current frame. All tiles use it. Each tile changes only the elements for its own columns.
type work struct {
	header header
	used   frameModel
	format
	parallel bool

	picture       *picture // It is the last frame until the header of the next frame is complete.
	motion        []motion
	segments      []uint8
	lastMotion    []motion     // It is nil if the frame does not use the vectors of the last frame.
	lastSegments  []uint8      // It can be nil.
	sources       [3]reference // For the indexes in [header.references].
	columns, rows int          // The size of the frame in units of 8 samples.
	squareColumns int          // The size of the frame in squares with 64x64 samples.
	squareRows    int
	stride        int // The number of units in a row of motion and segments.

	// These fields have the properties of the blocks above. The first two are for units of 8 samples, and the others are for units of
	// 4 samples.
	above         []neighbor
	filterSquares []filterSquare
	aboveModes    []uint8
	aboveVectors  [][2]vector
	aboveNonzero  [3][]bool
	lines         *samples // The last row of samples of the squares above, before the loop filter.
	linesFormat   format

	thresholds [64]thresholds
	shift      uint // The number of bits in a sample, without the first 8.
	tiles      []*tile
}

// prepare changes all fields to the values at the start of a frame.
func (w *work) prepare() {
	w.columns, w.rows = (w.width+7)/8, (w.height+7)/8
	w.squareColumns, w.squareRows = w.squares()
	w.stride = 8 * w.squareColumns
	w.motion, w.segments = w.picture.motion, w.picture.segments

	w.above = cleared(w.above, w.stride)
	for i := range w.above {
		w.above[i].mode = modeNearest
	}
	w.aboveModes = cleared(w.aboveModes, 2*w.stride)
	for i := range w.aboveModes {
		w.aboveModes[i] = modeMean
	}
	w.aboveVectors = cleared(w.aboveVectors, 2*w.stride)
	for plane := range w.aboveNonzero {
		w.aboveNonzero[plane] = cleared(w.aboveNonzero[plane], 2*w.stride)
	}
	w.filterSquares = cleared(w.filterSquares, w.squareColumns*w.squareRows)
	w.thresholds = thresholdsOf(w.header.sharpness)
	w.shift = uint(w.depth - 8)

	if w.lines == nil || w.linesFormat != w.format {
		lines, _, _ := newSamples(&w.format, w.squareColumns, 1, func(size int) []byte { return make([]byte, size) })
		w.lines = &lines
		if w.linesFormat.depth != w.depth {
			w.tiles = nil // The tiles have functions for the depth.
		}
		w.linesFormat = w.format
	}
	count := 1 << uint(w.header.columnsLog2)
	for len(w.tiles) < count {
		w.tiles = append(w.tiles, &tile{work: w, painter: newPainter(w.depth)})
	}
	w.tiles = w.tiles[:count]
	for i, t := range w.tiles {
		t.start, t.end = tileStart(i, w.header.columnsLog2, w.squareColumns), tileStart(i+1, w.header.columnsLog2, w.squareColumns)
		t.counts = counts{}
		t.invalidReference = false
	}
}

// tileStart returns the first unit of 8 samples of a tile.
//
// Parameters:
//   - index: the number of the tile.
//   - log2: the number of tiles.
//   - squares: the size of the frame in squares with 64x64 samples.
func tileStart(index, log2, squares int) int { return 8 * (index * squares >> uint(log2)) }

// hasInvalidReference tells if a block uses a reference whose size is not permitted.
func (w *work) hasInvalidReference() bool {
	for _, t := range w.tiles {
		if t.invalidReference {
			return true
		}
	}
	return false
}

// decode decodes all tiles. It returns the numbers of the symbols.
//
// Parameters:
//   - data: the data after the header.
func (w *work) decode(data []byte) (*counts, error) {
	columns, rows := 1<<uint(w.header.columnsLog2), 1<<uint(w.header.rowsLog2)
	coders, err := splitTiles(data, columns, rows)
	rows = len(coders) / columns // The complete rows come before an incorrect tile.
	last := tileStart(rows, w.header.rowsLog2, w.squareRows)

	// Each tile sends a message after each row of squares. The loop filter can then operate on this row, because the subsequent
	// rows do not use its samples.
	var progress []chan struct{}
	for i, t := range w.tiles {
		t.coders, t.exhausted = nil, -1
		for row := range rows {
			t.coders = append(t.coders, &coders[row*columns+i])
		}
		if !w.parallel {
			continue
		}
		ready := make(chan struct{}, w.squareRows)
		progress = append(progress, ready)
		go func() {
			for row := 0; row < last; row += 8 {
				t.decodeRow(row)
				ready <- struct{}{}
			}
		}()
	}
	for row := 0; row < last; row += 8 {
		for i, t := range w.tiles {
			if w.parallel {
				<-progress[i]
			} else {
				t.decodeRow(row)
			}
		}
		if w.header.level > 0 {
			for column := 0; column < w.columns; column += 8 {
				w.tiles[0].painter.deblock(w, row, column)
			}
		}
	}

	if first := w.firstExhausted(); first >= 0 {
		w.forget(first)
		return nil, invalid("end of a tile")
	}
	if err != nil {
		return nil, err
	}
	total := &w.tiles[0].counts
	for _, t := range w.tiles[1:] {
		total.add(&t.counts)
	}
	return total, nil
}

// decodeRow decodes the squares of one row. It does nothing after the end of the data.
//
// Parameters:
//   - row: the row in units of 8 samples.
func (t *tile) decodeRow(row int) {
	if t.exhausted >= 0 {
		return
	}
	index := 0
	for row >= tileStart(index+1, t.header.rowsLog2, t.squareRows) {
		index++
	}
	t.coder = t.coders[index]
	t.startRow()
	for column := t.start; column < t.end; column += 8 {
		if t.coder.IsExhausted() {
			t.exhausted = row/8*t.squareColumns + column/8
			return
		}
		t.decodeSquare(row, column, 0)
	}
	if row+8 < t.rows {
		t.painter.keepLine(t, row)
	}
}

// firstExhausted returns the number of the first square that has no data, or -1.
func (w *work) firstExhausted() int {
	first := -1
	for _, t := range w.tiles {
		if t.exhausted >= 0 && (first < 0 || t.exhausted < first) {
			first = t.exhausted
		}
	}
	return first
}

// forget removes the properties of the blocks after an error. The next frame can use them, and FFmpeg does not decode these
// blocks.
//
// Parameters:
//   - first: the number of the first square.
func (w *work) forget(first int) {
	for square := first; square < w.squareColumns*w.squareRows; square++ {
		for y := range 8 {
			at := (square/w.squareColumns*8+y)*w.stride + square%w.squareColumns*8
			clear(w.motion[at:][:8])
			clear(w.segments[at:][:8])
		}
	}
}
