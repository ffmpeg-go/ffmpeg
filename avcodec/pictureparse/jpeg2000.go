// Parser for JPEG 2000 pictures
// Copyright (c) 2020 Gautam Ramakrishnan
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

// Ported to Go from libavcodec/jpeg2000_parser.c in FFmpeg 9.1.

package pictureparse

import "github.com/avsuite-go/ffmpeg/avcodec"

// jpeg2000Form is the form of a picture.
type jpeg2000Form int

const (
	jpeg2000Unknown    jpeg2000Form = iota
	jpeg2000File                    // A JP2 file, which contains a codestream.
	jpeg2000Codestream              // A codestream that is alone.
)

// jpeg2000 finds the end of a JPEG 2000 picture.
type jpeg2000 struct {
	form         jpeg2000Form
	read         uint64 // The number of bytes that the parser examined.
	skip         uint32 // The number of bytes that are not important.
	signature    int    // The number of bytes of the JP2 signature that the parser must read.
	tilePart     int    // The number of bytes of the header of a part of a tile that the parser must read.
	inCodestream bool
	isComplete   bool // The parser found the end of the codestream in a JP2 file.
	toEnd        bool // The parser ignores all bytes before the marker for the end.
}

// hasSize tells if a segment with its size comes after a marker.
//
// Parameters:
//   - marker: the marker.
func (jpeg2000) hasSize(marker uint16) bool {
	switch marker {
	case 0xFF4F, 0xFF90, 0xFF92, 0xFF93, 0xFFD9:
		return false
	}
	return marker >= 0xFF00
}

// findEnd implements [finder].
func (j *jpeg2000) findEnd(in *input) int {
	const (
		signature = 0x6A5020200D0A870A
		start     = 0xFF4F
		tilePart  = 0xFF90
		tileData  = 0xFF93
		packet    = 0xFF91
		end       = 0xFFD9
	)
	data := in.data
	if len(data) == 0 {
		return 0
	}
	// complete prepares the parser for the next picture.
	complete := func(next int) int {
		*j, in.Started, in.State64 = jpeg2000{}, false, 0
		return next
	}
	state := in.State64
	for i := 0; i < len(data); i++ {
		state = state<<8 | uint64(data[i])
		j.read++
		if j.skip > 0 {
			// The last 8 bytes must be in the state.
			if n := min(int64(j.skip)-8, int64(len(data)-i-9)); n > 0 {
				j.skip -= uint32(n)
				i += int(n)
				j.read += uint64(n)
			}
			j.skip--
			continue
		}
		if j.tilePart > 0 {
			if size := uint32(state); j.tilePart == 1 && size > 9 {
				j.skip = size - 9
			}
			j.tilePart--
			continue
		}
		marker := uint16(state)
		if j.toEnd {
			if marker == packet {
				j.skip = 5
			}
			if marker != end {
				continue
			}
		}
		if j.signature > 0 {
			if j.signature == 1 && state == signature {
				if in.Started {
					return complete(i - 11)
				}
				in.Started, j.form = true, jpeg2000File
			}
			j.signature--
		}
		switch {
		case uint32(state) == 0x0C && j.read >= 3: // The size of the box with the signature.
			j.signature = 8
		case marker == start:
			j.inCodestream = true
			if !in.Started {
				in.Started, j.form = true, jpeg2000Codestream
			} else if j.form == jpeg2000File && j.isComplete {
				return complete(i - 1)
			}
		case marker == end:
			if in.Started && j.form == jpeg2000File {
				j.isComplete = true
			} else if in.Started && j.form == jpeg2000Codestream {
				return complete(i + 1)
			}
			j.inCodestream, j.toEnd = false, false
		case !j.inCodestream:
		case marker == tilePart:
			j.tilePart = 8
		case marker == tileData:
			j.toEnd = true
		case j.hasSize(uint16(state>>16)) && in.Started && marker != 0:
			j.skip = uint32(marker) - 1
			// Go to the size of the next segment if there is one.
			if next := i + int(j.skip); next+1 < len(data) && j.hasSize(uint16(data[next])<<8|uint16(data[next+1])) {
				j.skip += 2
			}
		}
	}
	in.State64 = state
	return avcodec.NotFound
}
