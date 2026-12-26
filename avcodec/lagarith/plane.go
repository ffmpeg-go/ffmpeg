// Lagarith lossless decoder
// Copyright (c) 2009 Nathan Caldwell <saintdev (at) gmail.com>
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

// Ported to Go from libavcodec/lagarith.c in FFmpeg 9.1.

package lagarith

import (
	"encoding/binary"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are values of the first byte of a plane. A smaller value is the number of zeros before a code for a run of zeros.
const (
	planeStored = 4    // The plane has no range coding. The remaining bits give the number of zeros before a run.
	planeOther  = 8    // The first value that is not permitted.
	planeSolid  = 0xFF // All pixels have the same value.
)

var errPlane = fmt.Errorf("Lagarith plane: %w", avutil.ErrInvalidData)

// plane decodes one plane of a picture. The first row in the stream is the bottom row for an RGB format.
type plane struct {
	format        avutil.PixelFormat
	isRGB         bool
	isLuma        bool   // The plane has the full width.
	source        []byte // The data. The end is the end of the packet.
	pixels        []byte
	stride        int
	width, height int

	zeros int // The number of zeros that the decoder must write before the next code.
	err   error
}

// row returns the pixels of one row.
//
// Parameters:
//   - y: the number of the row in the order of the stream.
func (p *plane) row(y int) []byte {
	if p.isRGB {
		y = p.height - 1 - y
	}
	return p.pixels[y*p.stride:][:p.width]
}

// decode makes the pixels. The result is in the fields zeros and err.
func (p *plane) decode() {
	if p.err = errPlane; len(p.source) < 2 {
		return
	}
	kind, data := p.source[0], p.source[1:]
	switch {
	case kind == planeSolid:
		for y := range p.height {
			row := p.row(y)
			for x := range row {
				row[x] = data[0]
			}
		}
		p.err = nil // A prediction is not necessary.
		return
	case kind < planeStored:
		p.err = p.decodeRange(int(kind), data)
	case kind == planeStored:
		if len(data) < p.width*p.height {
			return
		}
		for y := range p.height {
			copy(p.row(y), data[y*p.width:])
		}
		p.err = nil
	case kind < planeOther:
		p.err = p.decodeRuns(int(kind-planeStored), data)
	}
	if p.err != nil {
		return
	}
	for y := range p.height {
		if p.format == avutil.PixelFormatYUV422P {
			p.predictYUY2(y)
		} else {
			p.predict(y)
		}
	}
}

// decodeRange decodes the values of a plane with range coding.
//
// Parameters:
//   - escape: the number of zeros before a code for a run. Zero means that there are no codes for runs.
//   - data: the data after the type of the plane.
func (p *plane) decodeRange(escape int, data []byte) error {
	const sizeBytes = 4
	if len(data) < sizeBytes {
		return errPlane
	}
	if escape != 0 && binary.LittleEndian.Uint32(data) < uint32(p.width*p.height) {
		data = data[sizeBytes:] // This is the number of codes. The decoder does not use it.
	}
	r, err := newRangeDecoder(data)
	if err != nil {
		return err
	}
	const mostMissing = 4 // The largest number of bytes that a correct plane can read after its end.
	count := 0            // The number of zeros before the current position.
	for y := range p.height {
		if r.missing > mostMissing {
			return errPlane
		}
		row := p.row(y)
		for x := p.writeZeros(row); x < len(row); {
			v := r.next()
			row[x] = v
			x++
			if count++; v != 0 {
				count = 0
			}
			if escape != 0 && count == escape {
				count = 0
				p.zeros = runLength(r.next())
				x += p.writeZeros(row[x:])
			}
		}
	}
	return nil
}

// runLength returns the number of zeros for a code. The codes 0, 255, 1 and 254 are for 0, 1, 2 and 3 zeros.
//
// Parameters:
//   - code: the code.
func runLength(code byte) int { return int(code<<1 ^ byte(int8(code)>>7)) }

// writeZeros writes the zeros of the current run and returns their number.
//
// Parameters:
//   - row: the remaining part of a row. If the run is longer, the function keeps the other zeros for the next row.
func (p *plane) writeZeros(row []byte) int {
	count := min(p.zeros, len(row))
	clear(row[:count])
	p.zeros -= count
	return count
}

// decodeRuns decodes a plane that has codes for runs, but no range coding. FFmpeg does not write the last two pixels of a row.
//
// Parameters:
//   - escape: the number of zeros before a code for a run.
//   - data: the data after the type of the plane.
func (p *plane) decodeRuns(escape int, data []byte) error {
	for y := range p.height {
		used, ok := p.decodeRunRow(p.row(y), data, escape)
		if !ok {
			return errPlane
		}
		data = data[used:]
	}
	return nil
}

// decodeRunRow decodes one row for [plane.decodeRuns]. It returns the number of bytes that it read.
//
// Parameters:
//   - row: the pixels.
//   - data: the remaining data.
//   - escape: refer to [plane.decodeRuns].
func (p *plane) decodeRunRow(row, data []byte, escape int) (used int, ok bool) {
	clear(row)
	const unused = 2
	x, last, count := 0, len(row)-unused, 0 // count is the number of bytes of the last copy.
	for {
		if p.zeros != 0 {
			zeros := min(p.zeros, len(row)-count)
			if last-x < zeros {
				return used, false
			}
			p.zeros -= zeros
			x += zeros
		}
		isRun := false
		for !isRun && x < last {
			source := data[used:]
			for count = 0; !isRun && x+count < last; {
				count++
				if count+2 >= len(source) {
					return used, false
				}
				isRun = source[count] == 0 && (escape >= 2 || source[count+1] == 0) && (escape >= 3 || source[count+2] == 0)
			}
			if isRun {
				count += escape
				if count > last-x || count >= len(source) {
					return used, false
				}
				p.zeros = runLength(source[count])
				used++
			}
			copy(row[x:], source[:count])
			x += count
			used += count
		}
		if !isRun {
			return used, true
		}
	}
}

// predict adds the prediction to a row of an RGB or YV12 picture. The predictor for the first pixel of a row is the last
// pixel of the row before.
//
// Parameters:
//   - y: the number of the row in the order of the stream.
func (p *plane) predict(y int) {
	row := p.row(y)
	if y == 0 {
		addLeft(row)
		return
	}
	above := p.row(y - 1)
	left := above[p.width-1]
	corner := left // Thus, the predictor for the first pixel is the pixel in the row before.
	if y > 1 {
		corner = p.row(y - 2)[p.width-1]
	} else if p.format == avutil.PixelFormatYUV420P {
		corner = above[0]
	}
	above = above[:len(row)]
	for x, top := range above {
		gradient := int(left) + int(top) - int(corner)
		left = byte(min(max(gradient, int(min(left, top))), int(max(left, top)))) + row[x]
		corner = top
		row[x] = left
	}
}

// addLeft adds the pixel at the left side to each value.
//
// Parameters:
//   - row: the values.
func addLeft(row []byte) {
	left := byte(0)
	for x := range row {
		left += row[x]
		row[x] = left
	}
}

// predictYUY2 adds the prediction to a row of a YUY2 picture. The gradient has only 8 bits.
//
// Parameters:
//   - y: the number of the row.
func (p *plane) predictYUY2(y int) {
	row := p.row(y)
	if y == 0 {
		if p.isLuma {
			row = row[1:] // The first pixel has no effect on the second pixel.
		}
		addLeft(row)
		return
	}
	above := p.row(y - 1)
	left, start := above[p.width-1], 0
	var corner byte
	if y > 1 {
		corner = p.row(y - 2)[p.width-1]
	} else {
		start = 2
		if p.isLuma {
			start = 4
		}
		start = min(start, p.width)
		corner = above[start-1]
		for x := range start {
			left += row[x]
			row[x] = left
		}
	}
	above = above[:len(row)]
	for x := start; x < len(row); x++ {
		top := above[x]
		gradient := left + top - corner
		left = min(max(gradient, min(left, top)), max(left, top)) + row[x]
		corner = top
		row[x] = left
	}
}

// newRangeDecoder reads the frequencies of the symbols and makes a decoder for the data after them.
//
// Parameters:
//   - data: the data.
func newRangeDecoder(data []byte) (*rangeDecoder, error) {
	r := &rangeDecoder{}
	bits := bitio.NewReader(data)
	if !r.readFrequencies(&bits) {
		return nil, fmt.Errorf("frequencies of the symbols: %w", errPlane)
	}
	bits.Align()
	r.start(bits.Rest())
	return r, nil
}
