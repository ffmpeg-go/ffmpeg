// Parsers for pictures with their size in the header
// Copyright (c) 2009 Peter Holik, 2012-2013 Paul B Mahol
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

package pictureparse

import (
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
)

// sized finds the end of a picture that has its size after the first bytes. The sources are bmp_parser.c and webp_parser.c.
type sized struct {
	headerSize int                      // The number of bytes that the parser examines.
	first      int                      // The number of these bytes that start needs.
	start      func(last uint64) uint32 // Returns the size of the picture, or zero if last is not the start of one.
	check      func(last uint64) bool   // Examines the end of the header.

	examined int // The number of bytes after the first ones, plus one. Zero before the start of a picture.
	size     uint32
	left     uint32 // The number of bytes that are left after the header.
	position int    // The number of bytes that the last call of findEnd used.
}

// newBMP makes the parser for BMP pictures.
func newBMP() finder {
	return &sized{headerSize: 18, first: 8, start: func(last uint64) uint32 {
		if size := bits.ReverseBytes32(uint32(last >> 16)); last>>48 == 'B'<<8|'M' && size > 17 {
			return size
		}
		return 0
	}, check: func(last uint64) bool {
		size := bits.ReverseBytes32(uint32(last)) // The size of the second header.
		return size >= 12 && size <= 200
	}}
}

// newWebP makes the parser for WebP pictures.
func newWebP() finder {
	return &sized{headerSize: 16, first: 8, start: func(last uint64) uint32 {
		if size := bits.ReverseBytes32(uint32(last)); last>>32 == 'R'<<24|'I'<<16|'F'<<8|'F' && size > 15 && size <= 1<<32-1-10 {
			return size + 8
		}
		return 0
	}, check: func(last uint64) bool { return last>>32 == 'W'<<24|'E'<<16|'B'<<8|'P' }}
}

// findEnd implements [finder].
func (s *sized) findEnd(in *input) int {
	state, limit := in.State64, s.headerSize-s.first
	i := 0
	defer func() { s.position = i }()
	for {
		if s.examined > limit { // The parser knows the size.
			if s.left == 0 {
				return avcodec.NotFound
			}
			n := min(uint64(s.left), uint64(len(in.data)))
			i = int(n)
			if s.left -= uint32(n); s.left != 0 {
				return avcodec.NotFound
			}
			s.examined = 0
		}
		for ; i < len(in.data); i++ {
			state = state<<8 | uint64(in.data[i])
			switch {
			case s.examined == 0:
				if size := s.start(state); size != 0 {
					s.examined, s.size = 1, size
				}
				continue
			case s.examined < limit:
				s.examined++
				continue
			case !s.check(state):
				s.examined = 0
				continue
			}
			s.examined++
			s.left = s.size + uint32(i-(s.headerSize-1))
			in.State64 = 0
			if in.Buffered()+i >= s.headerSize {
				return i - (s.headerSize - 1) // The bytes before the header belong to the picture before this one.
			}
			break
		}
		if s.examined <= limit {
			in.State64 = state
			return avcodec.NotFound
		}
	}
}

// reset implements [resetter].
func (s *sized) reset(_ *input, next int) {
	if next != avcodec.NotFound && next < 0 {
		s.examined = max(s.examined-s.position-1, 0) // Some bytes of the header are examined again.
	} else {
		s.examined = 0
	}
}

// png finds the last chunk of a PNG or MNG picture. The source is png_parser.c.
type png struct {
	position int32  // The position in the chunk. It is -1 in the contents of the last chunk.
	size     uint32 // The size of the contents and the checksum.
	left     uint32 // The number of bytes of the chunk that are left.
}

// findEnd implements [finder].
func (p *png) findEnd(in *input) int {
	const signature, signatureMNG = 0x89504E470D0A1A0A, 0x8A4D4E470D0A1A0A
	i, data := 0, in.data
	if !in.Started {
		i = len(data)
		in.find(func(last uint64, position int) bool {
			if in.Started = last == signature || last == signatureMNG; in.Started {
				i = position
			}
			return in.Started
		})
	} else if p.left != 0 {
		n := uint32(min(uint64(p.left), uint64(len(data))))
		if p.left -= n; p.left != 0 {
			return avcodec.NotFound
		}
		if i = int(n); p.position == -1 {
			return i
		}
	}
	for ; in.Started && i < len(data); i++ {
		in.State = in.State<<8 | uint32(data[i])
		switch p.position {
		case 3:
			if p.size = in.State; p.size > 0x7FFFFFFF {
				p.position, in.Started = 0, false
				return avcodec.NotFound
			}
			p.size += 4
		case 7:
			if p.size >= uint32(len(data)-i) {
				p.left = p.size - uint32(len(data)-i) + 1
			}
			if in.State == 'I'<<24|'E'<<16|'N'<<8|'D' {
				if p.left == 0 {
					return int(p.size) + i + 1
				}
				p.position = -1
				return avcodec.NotFound
			}
			if p.position = 0; p.left != 0 {
				return avcodec.NotFound
			}
			i += int(p.size)
			continue
		}
		p.position++
	}
	return avcodec.NotFound
}

// reset implements [resetter].
func (p *png) reset(in *input, _ int) { p.position, in.Started = 0, false }

// dpx finds the start of the next DPX picture after the size of the present one. The source is dpx_parser.c.
type dpx struct {
	position int // The number of bytes after the first ones.
	left     uint32
	isBig    bool // The numbers are in big-endian order.
}

// isStart tells if the last 4 bytes are the start of a picture.
//
// Parameters:
//   - last: the bytes.
func (dpx) isStart(last uint32) bool {
	const start = 'S'<<24 | 'D'<<16 | 'P'<<8 | 'X'
	return last == start || bits.ReverseBytes32(last) == start
}

// findEnd implements [finder].
func (d *dpx) findEnd(in *input) int {
	const (
		sizeEnd  = 17   // The position after the size of the file.
		examined = 19   // The bytes of the file before that position.
		smallest = 1664 // The size of the headers.
	)
	i, data, next := 0, in.data, avcodec.NotFound
	if len(data) == 0 {
		next = 0
	}
	if !in.Started {
		for ; i < len(data); i++ {
			if in.State = in.State<<8 | uint32(data[i]); d.isStart(in.State) {
				in.Started, d.position, d.isBig = true, 0, data[i] == 'X'
				break
			}
		}
	} else if d.left != 0 {
		n := uint32(min(uint64(d.left), uint64(len(data))))
		i = int(n)
		if d.left -= n; d.left != 0 {
			return next
		}
	}
	for ; in.Started && i < len(data); i++ {
		in.State = in.State<<8 | uint32(data[i])
		d.position++
		if d.position == sizeEnd {
			size := in.State
			if !d.isBig {
				size = bits.ReverseBytes32(size)
			}
			if size <= smallest {
				in.Started = false
				return next
			}
			if rest := uint32(len(data) - i + examined); size > rest {
				d.left = size - rest
			}
			return next // The start of the next picture can only be in the data of the next calls.
		}
		if d.position > sizeEnd && d.isStart(in.State) {
			return i - 3
		}
	}
	return next
}

// reset implements [resetter].
func (d *dpx) reset(in *input, _ int) { in.Started = false }
