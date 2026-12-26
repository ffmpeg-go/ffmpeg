// Copyright (c) 2008 Konstantin Shishkov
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

// Ported to Go from libavcodec/faxcompr.c in FFmpeg 9.1.

// Package fax decompresses the black and white pictures of the standards ITU-T T.4 and T.6 for facsimile machines. TIFF files
// contain such data.
package fax

import (
	"math/bits"
	"sync"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// Format is the type of the compression.
type Format int

const (
	Modified      Format = iota // Each row has the lengths of its runs, and starts at a byte.
	Group3                      // Each row has the lengths of its runs.
	Group3Changes               // A bit before each row tells if it has the lengths of its runs or the changes from the previous row.
	Group4                      // All rows have the changes from the previous row.
)

// symbols is the number of codes for the length of a run.
const symbols = 104

// codeBits has the codes for white and for black runs. Refer to [runLength].
var codeBits = [2][symbols]uint8{
	{
		0x35, 0x07, 0x07, 0x08, 0x0B, 0x0C, 0x0E, 0x0F, 0x13, 0x14, 0x07, 0x08, 0x08, 0x03, 0x34, 0x35,
		0x2A, 0x2B, 0x27, 0x0C, 0x08, 0x17, 0x03, 0x04, 0x28, 0x2B, 0x13, 0x24, 0x18, 0x02, 0x03, 0x1A,
		0x1B, 0x12, 0x13, 0x14, 0x15, 0x16, 0x17, 0x28, 0x29, 0x2A, 0x2B, 0x2C, 0x2D, 0x04, 0x05, 0x0A,
		0x0B, 0x52, 0x53, 0x54, 0x55, 0x24, 0x25, 0x58, 0x59, 0x5A, 0x5B, 0x4A, 0x4B, 0x32, 0x33, 0x34,
		0x1B, 0x12, 0x17, 0x37, 0x36, 0x37, 0x64, 0x65, 0x68, 0x67, 0xCC, 0xCD, 0xD2, 0xD3, 0xD4, 0xD5,
		0xD6, 0xD7, 0xD8, 0xD9, 0xDA, 0xDB, 0x98, 0x99, 0x9A, 0x18, 0x9B, 0x08, 0x0C, 0x0D, 0x12, 0x13,
		0x14, 0x15, 0x16, 0x17, 0x1C, 0x1D, 0x1E, 0x1F,
	},
	{
		0x37, 0x02, 0x03, 0x02, 0x03, 0x03, 0x02, 0x03, 0x05, 0x04, 0x04, 0x05, 0x07, 0x04, 0x07, 0x18,
		0x17, 0x18, 0x08, 0x67, 0x68, 0x6C, 0x37, 0x28, 0x17, 0x18, 0xCA, 0xCB, 0xCC, 0xCD, 0x68, 0x69,
		0x6A, 0x6B, 0xD2, 0xD3, 0xD4, 0xD5, 0xD6, 0xD7, 0x6C, 0x6D, 0xDA, 0xDB, 0x54, 0x55, 0x56, 0x57,
		0x64, 0x65, 0x52, 0x53, 0x24, 0x37, 0x38, 0x27, 0x28, 0x58, 0x59, 0x2B, 0x2C, 0x5A, 0x66, 0x67,
		0x0F, 0xC8, 0xC9, 0x5B, 0x33, 0x34, 0x35, 0x6C, 0x6D, 0x4A, 0x4B, 0x4C, 0x4D, 0x72, 0x73, 0x74,
		0x75, 0x76, 0x77, 0x52, 0x53, 0x54, 0x55, 0x5A, 0x5B, 0x64, 0x65, 0x08, 0x0C, 0x0D, 0x12, 0x13,
		0x14, 0x15, 0x16, 0x17, 0x1C, 0x1D, 0x1E, 0x1F,
	},
}

// codeLengths has the number of bits of each code.
var codeLengths = [2][symbols]uint8{
	{
		8, 6, 4, 4, 4, 4, 4, 4, 5, 5, 5, 5, 6, 6, 6, 6, 6, 6, 7, 7, 7, 7, 7, 7, 7, 7,
		7, 7, 7, 8, 8, 8, 8, 8, 8, 8, 8, 8, 8, 8, 8, 8, 8, 8, 8, 8, 8, 8, 8, 8, 8, 8,
		8, 8, 8, 8, 8, 8, 8, 8, 8, 8, 8, 8, 5, 5, 6, 7, 8, 8, 8, 8, 8, 8, 9, 9, 9, 9,
		9, 9, 9, 9, 9, 9, 9, 9, 9, 9, 9, 6, 9, 11, 11, 11, 12, 12, 12, 12, 12, 12, 12, 12, 12, 12,
	},
	{
		10, 3, 2, 2, 3, 4, 4, 5, 6, 6, 7, 7, 7, 8, 8, 9, 10, 10, 10, 11, 11, 11, 11, 11, 11, 11,
		12, 12, 12, 12, 12, 12, 12, 12, 12, 12, 12, 12, 12, 12, 12, 12, 12, 12, 12, 12, 12, 12, 12, 12, 12, 12,
		12, 12, 12, 12, 12, 12, 12, 12, 12, 12, 12, 12, 10, 12, 12, 12, 12, 12, 12, 13, 13, 13, 13, 13, 13, 13,
		13, 13, 13, 13, 13, 13, 13, 13, 13, 13, 13, 13, 13, 11, 11, 11, 12, 12, 12, 12, 12, 12, 12, 12, 12, 12,
	},
}

// runLength returns the length of the run for a code. A code with a length of 64 or more is only the first part of a run.
//
// Parameters:
//   - code: the number of the code.
func runLength(code int) int32 {
	if code < 64 {
		return int32(code)
	}
	return int32(code-63) * 64
}

// These are the modes, which describe a change of the color in relation to the previous row.
const (
	modePass       = 0
	modeHorizontal = 1
	modeVertical   = 5 // The change is at the same column. The modes from 2 to 8 are for a distance of -3 to 3 columns.
	modeExtension  = 9
	modeEnd        = 10
)

// tables has the variable-length codes.
type tables struct {
	modes *bitio.VLC
	runs  [2]*bitio.VLC // For white and for black.
}

// newTables returns the variable-length codes.
var newTables = sync.OnceValue(func() *tables {
	t := &tables{modes: bitio.MustVLC(9, bitio.Codes([]uint8{4, 3, 7, 6, 3, 1, 3, 6, 7, 7, 9}, []uint8{1, 1, 2, 2, 2, 1, 3, 3, 3, 1, 1}))}
	for color := range t.runs {
		codes := bitio.Codes(codeLengths[color][:], codeBits[color][:])
		for i := range codes {
			codes[i].Symbol = runLength(i)
		}
		t.runs[color] = bitio.MustVLC(9, codes)
	}
	return t
})

// decoder decompresses the rows. A row is a list of runs. The first run is white, and the color changes after each run.
type decoder struct {
	bitio.Reader
	*tables
	width    int
	runs     []int // The runs of the current row.
	count    int   // The number of runs.
	previous []int // The runs of the previous row.
}

// Decode decompresses a picture. After an error in a row of [Group4], the function does not change the remaining rows. For the
// other formats, it repeats the previous row.
//
// Parameters:
//   - dst: the picture. The highest bit of a byte is the first pixel. A one is black.
//   - stride: the distance between two rows.
//   - width, height: the size of the picture in pixels.
//   - src: the compressed data.
//   - format: the type of the compression.
func Decode(dst []byte, stride, width, height int, src []byte, format Format) error {
	d := &decoder{Reader: bitio.NewReader(src), tables: newTables(), width: width}
	size := width + 2
	d.runs, d.previous = make([]int, size), make([]int, size)
	d.previous[0] = width
	hasMarkers := d.Peek(12) == 1 || d.Peek(16) == 1
	for y := range height {
		d.count = 0
		var err error
		switch {
		case format == Group4:
			if err = d.readChanges(); err != nil {
				return err
			}
		case format == Modified:
			err = d.readRuns()
			d.Align()
		case hasMarkers && !d.findMarker():
			return nil
		case format == Group3 || d.Flag():
			err = d.readRuns()
		default:
			err = d.readChanges()
		}
		if err == nil {
			d.runs, d.previous = d.previous, d.runs
		}
		d.writeRow(dst[y*stride:][:(width+7)/8])
	}
	return nil
}

// findMarker goes to the end of the next marker, which is 11 zeros and a one. The result is false if there is none.
func (d *decoder) findMarker() bool {
	for state := ^uint32(0); d.Left() > 0; {
		state = state<<1 | d.Bit()
		if state&0xFFF == 1 {
			return true
		}
	}
	return false
}

// add adds a run to the row. The result is false if there are too many runs.
//
// Parameters:
//   - run: the length.
func (d *decoder) add(run int) bool {
	if d.count == len(d.runs) {
		return false
	}
	d.runs[d.count] = run
	d.count++
	return d.count < len(d.runs)
}

// readRuns reads a row that does not depend on the previous row.
func (d *decoder) readRuns() error {
	color, run, left := 0, 0, d.width
	for {
		if d.Left() <= 0 {
			return avutil.ErrInvalidData
		}
		length := int(d.VLC(d.tables.runs[color]))
		run += length
		switch {
		case length < 0:
			if d.Left() <= 12 || d.Peek(12) != 15 {
				return avutil.ErrInvalidData
			}
			d.Skip(12)
			isComplete, err := d.readPixels(&left, &color)
			if err != nil {
				return err
			}
			if isComplete {
				d.add(0)
				return nil
			}
		case length < 64:
			if !d.add(run) || run > left || run < 0 {
				return avutil.ErrInvalidData
			}
			if run == left {
				d.add(0)
				return nil
			}
			left -= run
			run = 0
			color ^= 1
		}
	}
}

// readPixels reads pixels without compression. The codes give the distance to the next black pixel.
//
// Parameters:
//   - left: the number of pixels to the end of the row. The function changes it.
//   - color: the color of the current run. The function changes it.
//
// The result is true at the end of the row.
func (d *decoder) readPixels(left, color *int) (isComplete bool, err error) {
	run, next := 0, 0
	for isEnd := false; !isEnd; {
		white := 0
		for {
			window := d.Peek(11)
			if window == 0 {
				return false, avutil.ErrInvalidData
			}
			zeros := 11 - bits.Len32(window)
			if d.Left() < zeros+1 {
				return false, avutil.ErrInvalidData
			}
			d.Skip(zeros + 1)
			if zeros > 5 {
				next = int(d.Bit())
				isEnd = true
				zeros -= 6
			}
			white += zeros
			if zeros != 5 {
				break
			}
		}
		black := 1
		if isEnd {
			black = 0
		}
		for i, length := range [2]int{white, black} {
			if length == 0 {
				continue
			}
			if *color != i {
				if !d.add(run) || *left <= run {
					return false, avutil.ErrInvalidData
				}
				*left -= run
				run = 0
				*color ^= 1
			}
			run += length
		}
	}
	if !d.add(run) || *left < run {
		return false, avutil.ErrInvalidData
	}
	if *left == run {
		return true, nil
	}
	*left -= run
	if *color ^= 1; next != *color {
		if !d.add(0) {
			return false, avutil.ErrInvalidData
		}
		*color = next
	}
	return false, nil
}

// readRun reads the length of one run, which can have more than one code.
//
// Parameters:
//   - color: 0 for white and 1 for black.
func (d *decoder) readRun(color int) (run int, err error) {
	for {
		if d.Left() <= 0 {
			return 0, avutil.ErrInvalidData
		}
		length := int(d.VLC(d.tables.runs[color]))
		if length < 0 {
			return 0, avutil.ErrInvalidData
		}
		run += length
		if length < 64 {
			return run, nil
		}
	}
}

// readChanges reads a row that depends on the previous row.
func (d *decoder) readChanges() error {
	color := 0
	column := 0             // The position in the current row.
	passed := 0             // The length of the run before the column.
	change := d.previous[0] // The column of a change in the previous row.
	next := 1               // The number of the run after the change.
	advance := func() bool {
		if next >= len(d.previous) {
			return false
		}
		change += d.previous[next]
		next++
		return true
	}
	for column < d.width {
		if d.Left() <= 0 {
			return avutil.ErrInvalidData
		}
		switch mode := int(d.VLC(d.modes)); mode {
		case modePass:
			if change < d.width && !advance() {
				return avutil.ErrInvalidData
			}
			passed += change - column
			column = change
			if change < d.width && !advance() || column > d.width {
				return avutil.ErrInvalidData
			}
		case modeHorizontal:
			for range 2 {
				run, err := d.readRun(color)
				if err != nil {
					return err
				}
				column += run
				if !d.add(run+passed) || column > d.width {
					return avutil.ErrInvalidData
				}
				passed = 0
				color ^= 1
			}
		case modeExtension, modeEnd:
			if d.Left() < 3 || d.Bits(3) != 7 || mode == modeEnd || passed != 0 {
				return avutil.ErrInvalidData
			}
			left := d.width - column
			isComplete, err := d.readPixels(&left, &color)
			if err != nil {
				return err
			}
			if column = d.width - left; isComplete {
				column = d.width
			}
		case -1:
			return avutil.ErrInvalidData
		default:
			run := change - column + mode - modeVertical
			if next--; next < 0 || run < 0 || column+run > d.width {
				return avutil.ErrInvalidData
			}
			change -= d.previous[next]
			column += run
			if !d.add(run + passed) {
				return avutil.ErrInvalidData
			}
			passed = 0
			color ^= 1
		}
		for column < d.width && change <= column {
			if !advance() || !advance() {
				return avutil.ErrInvalidData
			}
		}
	}
	if !d.add(passed) && passed != 0 {
		return avutil.ErrInvalidData
	}
	if passed != 0 {
		d.add(0)
	}
	return nil
}

// writeRow writes the last correct row.
//
// Parameters:
//   - dst: the pixels.
func (d *decoder) writeRow(dst []byte) {
	clear(dst)
	isBlack := false
	for i, start := 0, 0; start < d.width && i < len(d.previous); i++ {
		end := min(start+d.previous[i], d.width)
		if isBlack {
			setBits(dst, start, end)
		}
		start = end
		isBlack = !isBlack
	}
}

// setBits sets bits to one.
//
// Parameters:
//   - dst: the destination. The highest bit of a byte is the first one.
//   - start, end: the numbers of the first bit and of the bit after the last one.
func setBits(dst []byte, start, end int) {
	if start >= end {
		return
	}
	first, last := start>>3, (end-1)>>3
	head, tail := byte(0xFF)>>(start&7), byte(0xFF)<<(7-(end-1)&7)
	if first == last {
		dst[first] |= head & tail
		return
	}
	dst[first] |= head
	for i := first + 1; i < last; i++ {
		dst[i] = 0xFF
	}
	dst[last] |= tail
}
