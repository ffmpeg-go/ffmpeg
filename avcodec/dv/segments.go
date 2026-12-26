// Positions of the macroblocks in DV frames
// Copyright (c) 2002 Fabrice Bellard
// Copyright (c) 2004 Roman Shaposhnik
// Copyright (c) 2003 Roman Shaposhnik
// Copyright (c) 2006 Daniel Maas <dmaas@maasdigital.com>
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

// Ported to Go from libavcodec/dv.c in FFmpeg 9.1.

package dv

import "github.com/avsuite-go/ffmpeg/avutil"

// segmentSize is the number of macroblocks in a video segment. They share the bits that they do not use.
const segmentSize = 5

// segment is a part of a frame that a decoder can decode without the other parts.
type segment struct {
	offset int                   // The position of the data, in blocks of 80 bytes.
	places [segmentSize]position // The positions of the macroblocks.
}

// lastRow1080 is the position of the last row of macroblocks in a picture with 1080 rows.
const lastRow1080 = 134

// position is a position in a picture, in units of 8 pixels.
type position struct{ x, y int }

// segments returns all video segments of a frame.
func (p *Profile) segments() (list []segment) {
	const (
		perSequence  = 27 // The number of video segments in a DIF sequence.
		headerBlocks = 6
	)
	offset := 0
	for channel := range p.Channels {
		for sequence := range p.Segments {
			offset += headerBlocks
			for slot := range perSequence {
				if slot%3 == 0 {
					offset++ // An audio block.
				}
				isUnused := p.Height == 1080 && p.Second && channel != 0 && sequence == 11 || p.Height == 720 && p.Second && sequence > 9
				if !isUnused {
					s := segment{offset: offset}
					for m := range s.places {
						s.places[m] = p.place(channel, sequence, slot, m)
					}
					list = append(list, s)
				}
				offset += segmentSize
			}
		}
	}
	return list
}

// These tables have the order of the macroblocks in the picture.
var (
	rowOffsets      = [segmentSize]int{2, 6, 8, 0, 4}
	columnOffsets   = [segmentSize]int{2, 1, 3, 0, 4} // In units of a fifth part of the picture.
	startRows       = [...]int{0, 4, 9, 13, 18, 22, 27, 31, 36, 40}
	startColumns411 = [segmentSize]int{9, 4, 13, 0, 18}
)

// serpentine returns the row of a macroblock if the sequence goes down one column and up the next one.
//
// Parameters:
//   - i: the position in the sequence.
//   - rows: the number of rows.
func serpentine(i, rows int) int {
	if i/rows%2 != 0 {
		return rows - 1 - i%rows
	}
	return i % rows
}

// place returns the position of a macroblock.
//
// Parameters:
//   - channel, sequence, slot: the position of the segment in the frame.
//   - m: the number of the macroblock in the segment.
func (p *Profile) place(channel, sequence, slot, m int) position {
	switch {
	case p.Width == 1440:
		if channel == 0 && sequence == 11 {
			// This sequence has the macroblocks of the first row and of the last one, which has only half of the height.
			x := m*27 + slot
			if x < 90 {
				return position{2 * x, 0}
			}
			return position{4 * (x - 90), lastRow1080}
		}
		block := (channel*11+sequence)*27 + slot
		i, k := (4*channel+block+rowOffsets[m])%11, block/11%27
		return position{2 * (columnOffsets[m]*18 + channel%2*9 + k%9), 2 * ((i*3+k/9)*2 + channel/2 + 1)}
	case p.Width == 1280:
		block := (channel*10+sequence)*27 + slot
		i, k := (4*channel+sequence/5+2*block+rowOffsets[m])%10, block/5%27
		x, y := columnOffsets[m]*18+channel%2*9+k%9, (i*3+k/9)*2+channel/2+4
		if x >= 80 {
			x, y = move1280(x-80, y)
		}
		return position{2 * x, 2 * y}
	case p.Width == 960:
		block := (channel*10+sequence)*27 + slot
		i := (4*channel + sequence/5 + 2*block + rowOffsets[m]) % 10
		k := block/5%27 + i%2*3
		return position{2 * (columnOffsets[m]*12 + k%6 + 6*(channel%2)), 2 * (startRows[i] + k/6 + 45*(channel/2))}
	case p.Format == avutil.PixelFormatYUV411P:
		i := (sequence + rowOffsets[m]) % p.Segments
		k := slot
		if m == 1 || m == 2 {
			k += 3
		}
		x, y := startColumns411[m]+k/6, serpentine(k, 6)
		if x > 21 {
			return position{4 * x, 2*y + 6*i} // These macroblocks have half of the width and twice the height.
		}
		return position{4 * x, y + 6*i}
	}
	x, y, row := columnOffsets[m]*9+slot/3, serpentine(slot, 3), (sequence+rowOffsets[m])%p.Segments
	if p.Format == avutil.PixelFormatYUV422P {
		return position{2 * x, y + 3*(2*row+channel)}
	}
	return position{2 * x, 2 * (y + 3*row)}
}

// move1280 returns the position of a macroblock that is after the last column of a picture with 1280 columns. These macroblocks are in
// the first and the last rows of the picture.
//
// Parameters:
//   - x: the number of columns after the last one.
//   - y: the row.
func move1280(x, y int) (int, int) {
	const (
		first  = 4 // The first row that has such macroblocks.
		second = 36
		last   = 60
	)
	switch {
	case y < second:
		return (y-first)/4*10 + x, (y - first) % 4
	case y < last:
		return (y-second)/3*10 + x, 64 + (y-second)%3
	}
	return (y-last)*20 + 2*x, 67
}
