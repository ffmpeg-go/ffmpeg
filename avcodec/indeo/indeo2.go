// Intel Indeo 2 decoder
// Copyright (c) 2005 Konstantin Shishkov
// copyright (c) 2005 Konstantin Shishkov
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

// Ported to Go from libavcodec/indeo2.c and libavcodec/indeo2data.h in FFmpeg 9.1.

package indeo

import (
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

const (
	// indeo2Run is the first code for a number of pixels without a difference. A lower code is an index in the differences.
	indeo2Run = 0x80
	// gray is the middle of the range of a sample.
	gray = 0x80
)

// newIndeo2Codes makes the table with the codes when the first stream needs it.
var newIndeo2Codes = sync.OnceValue(func() *bitio.VLC {
	// The codes in ascending order. The codes for a run are at special positions, and the other ones have ascending indexes.
	groups := []struct{ length, last int }{{3, 4}, {5, 12}, {6, 20}, {8, 36}, {9, 52}, {10, 68}, {13, 132}, {14, 143}}
	runs := []int{2, 5, 8, 9, 12, 19, 22, 23, 28, 31, 34, 37, 40, 43, 46, 49}
	var lengths []int8
	var symbols []uint8
	run, index := indeo2Run, 1
	for _, g := range groups {
		for len(lengths) < g.last {
			if n := run - indeo2Run; n < len(runs) && runs[n] == len(lengths) {
				symbols = append(symbols, uint8(run))
				run++
			} else {
				symbols = append(symbols, uint8(index))
				index++
			}
			lengths = append(lengths, int8(g.length))
		}
	}
	codes, err := bitio.NewSwappedVLC(10, bitio.CodesFromLengths(lengths, symbols))
	if err != nil {
		panic(err)
	}
	return codes
})

// newIndeo2Deltas makes the tables with the differences for each index when the first stream needs them.
var newIndeo2Deltas = sync.OnceValue(func() (tables [4][indeo2Run][2]int) {
	for i, list := range indeo2Deltas {
		copy(tables[i][:], expandPairs(list, false))
	}
	return tables
})

// indeo2 decodes Indeo 2. A code is for two pixels.
type indeo2 struct {
	picture.Kept
	r      bitio.LittleReader
	codes  *bitio.VLC
	deltas [4][indeo2Run][2]int
}

// openIndeo2 makes the decoder of a stream.
//
// Parameters:
//   - stream: the format of the stream.
func openIndeo2(stream *avcodec.Parameters, _ *avutil.Options) (picture.Reader, error) {
	d := &indeo2{Kept: picture.NewKept(stream), codes: newIndeo2Codes(), deltas: newIndeo2Deltas()}
	d.Stream.PixelFormat = avutil.PixelFormatYUV410P
	return d, nil
}

// ReadPicture implements [picture.Reader].
func (d *indeo2) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	const (
		headerSize = 48
		intraAt    = 18   // The position of the byte that is not zero for a picture without a reference.
		tablesAt   = 0x22 // The position of the numbers of the two tables.
	)
	f, err := d.Previous()
	if err != nil {
		return nil, err
	}
	data := packet.Data
	if len(data) <= headerSize {
		return nil, picture.Invalid("size of the packet")
	}
	luma, chroma := data[tablesAt]&3, data[tablesAt]>>2
	if int(chroma) >= len(d.deltas) {
		return nil, picture.Invalid("number of a table")
	}
	d.r = bitio.NewLittleReader(data[headerSize:])
	read := d.readInter
	if data[intraAt] != 0 {
		read = d.readIntra
	}
	for _, p := range [3]struct {
		plane, shift int
		table        byte
	}{{0, 0, luma}, {2, 2, chroma}, {1, 2, chroma}} {
		width, height := f.Width>>p.shift, f.Height>>p.shift
		if width&1 != 0 {
			return nil, picture.Invalid("width of a plane")
		}
		if err := read(f, p.plane, width, height, &d.deltas[p.table]); err != nil {
			return nil, err
		}
	}
	return d.Show()
}

// errCode shows that a code of Indeo 2 is not correct.
var errCode = picture.Invalid("code")

// readIntra reads a plane without a reference. The prediction of a pixel is the one above it.
//
// Parameters:
//   - f: gets the plane.
//   - plane: the number of the plane.
//   - width, height: the size of the plane.
//   - deltas: the differences.
func (d *indeo2) readIntra(f *avutil.Frame, plane, width, height int, deltas *[indeo2Run][2]int) error {
	if width*height/32 > d.r.Left() {
		return picture.Invalid("size of the packet")
	}
	above := make([]byte, width)
	for x := range above {
		above[x] = gray
	}
	for y := range height {
		row := picture.Row(f, plane, y)[:width]
		for x := 0; x < width; {
			if y > 0 && d.r.Left() <= 0 {
				return errCode
			}
			code := int(d.r.VLC(d.codes))
			switch {
			case code >= indeo2Run:
				n := (code - indeo2Run + 1) * 2
				if x+n > width {
					return errCode
				}
				copy(row[x:x+n], above[x:])
				x += n
			case code > 0:
				delta := &deltas[code]
				row[x] = pixels.ClipUint8(int(above[x]) + delta[0])
				row[x+1] = pixels.ClipUint8(int(above[x+1]) + delta[1])
				x += 2
			default:
				return errCode
			}
		}
		above = row
	}
	return nil
}

// readInter reads the changes of a plane. The parameters are the same as for [indeo2.readIntra].
func (d *indeo2) readInter(f *avutil.Frame, plane, width, height int, deltas *[indeo2Run][2]int) error {
	for y := range height {
		row := picture.Row(f, plane, y)[:width]
		for x := 0; x < width; {
			if d.r.Left() <= 0 {
				return errCode
			}
			code := int(d.r.VLC(d.codes))
			switch {
			case code >= indeo2Run:
				x += (code - indeo2Run + 1) * 2
			case code > 0:
				delta := &deltas[code]
				row[x] = pixels.ClipUint8(int(row[x]) + delta[0]*3>>2)
				row[x+1] = pixels.ClipUint8(int(row[x+1]) + delta[1]*3>>2)
				x += 2
			default:
				return errCode
			}
		}
	}
	return nil
}
