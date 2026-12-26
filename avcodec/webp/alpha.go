// This file decodes the alpha planes of lossy WebP pictures.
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
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// alphaFilter tells which of the adjacent pixels predict an alpha value.
type alphaFilter uint8

const (
	filterNone alphaFilter = iota
	filterLeft
	filterAbove
	filterGradient
)

// alphaPlane is a chunk with an alpha plane.
type alphaPlane struct {
	data         []byte
	isCompressed bool // The data is a lossless picture without a header. The green values are the alpha values.
	filter       alphaFilter
}

// addTo decodes the plane.
//
// Parameters:
//   - f: gets the plane.
//   - l: the decoder for compressed planes.
func (a *alphaPlane) addTo(f *avutil.Frame, l *lossless) error {
	width, height := f.Width, f.Height
	if a.isCompressed {
		r := bitio.NewLittleReader(a.data)
		p, err := l.decode(&r, width, height)
		if err != nil {
			return err
		}
		for y := range height {
			dst := picture.Row(f, 3, y)[:width]
			for x, v := range p.row(y) {
				dst[x] = byte(v >> greenShift)
			}
		}
	} else {
		if len(a.data) < width*height {
			return picture.Invalid("size of the alpha plane")
		}
		for y := range height {
			copy(picture.Row(f, 3, y), a.data[y*width:][:width])
		}
	}
	if a.filter != filterNone {
		a.filter.undo(f)
	}
	return nil
}

// undo adds the predictions to the alpha plane.
//
// Parameters:
//   - f: the frame.
func (filter alphaFilter) undo(f *avutil.Frame) {
	row := picture.Row(f, 3, 0)[:f.Width]
	addLeft(row)
	for y := 1; y < f.Height; y++ {
		above := row
		row = picture.Row(f, 3, y)[:f.Width]
		row[0] += above[0]
		switch filter {
		case filterLeft:
			addLeft(row)
		case filterAbove:
			for x := 1; x < len(row); x++ {
				row[x] += above[x]
			}
		case filterGradient:
			for x := 1; x < len(row); x++ {
				row[x] += pixels.ClipUint8(int(row[x-1]) + int(above[x]) - int(above[x-1]))
			}
		}
	}
}

// addLeft adds the previous value to each value of a row.
//
// Parameters:
//   - row: the row.
func addLeft(row []byte) {
	for x := 1; x < len(row); x++ {
		row[x] += row[x-1]
	}
}
