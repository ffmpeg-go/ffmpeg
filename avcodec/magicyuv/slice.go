// Copyright (c) 2016 Paul B Mahol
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

// Ported to Go from libavcodec/magicyuv.c in FFmpeg 9.1.

package magicyuv

import (
	"github.com/avsuite-go/ffmpeg/avcodec/losslessvideo"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are the predictions of a sample.
const (
	predictLeft = iota + 1
	predictGradient
	predictMedian
)

// decodeSlice decodes a slice of all planes. If the data is not correct, the decoder keeps the samples that it has.
//
// Parameters:
//   - d: the decoder.
//   - f: the frame.
//   - slice: the number of the slice.
//   - table: returns the codes of a plane.
func decodeSlice[T losslessvideo.Sample](d *decoder, f *avutil.Frame, slice int, table func(p *plane) *losslessvideo.Table[T]) {
	mask := T(1)<<d.depth - 1
	start := slice * d.sliceHeight
	height := min(d.sliceHeight, f.Height-start)
	for i := range d.planes {
		p := &d.planes[i]
		width := (f.Width + 1<<p.shiftX - 1) >> p.shiftX
		rows := func(y int) []T { return avutil.View[T](picture.Row(f, p.index, start>>p.shiftY+y))[:width] }
		planeHeight := (height + 1<<p.shiftY - 1) >> p.shiftY
		data := p.slices[slice]
		const headerSize = 2
		flags, predictor := data[0], data[1]
		if !readSamples(data[headerSize:], flags&1 != 0, d.depth, planeHeight, table(p), rows) {
			return
		}
		step := 1
		if d.isInterlaced {
			step = 2
		}
		predict(int(predictor), step, planeHeight, mask, rows)
	}
	if !d.isRGB {
		return
	}
	const green, blue, red = 0, 1, 2
	for y := start; y < start+height; y++ {
		base := avutil.View[T](picture.Row(f, green, y))
		for _, plane := range []int{blue, red} {
			losslessvideo.AddRow(avutil.View[T](picture.Row(f, plane, y))[:f.Width], base, mask)
		}
	}
}

// readSamples reads the differences for one plane of a slice.
//
// Parameters:
//   - data: the data after the header of the slice.
//   - isStored: true if the samples have no codes.
//   - depth: the number of bits of a sample.
//   - height: the number of rows.
//   - table: the codes.
//   - row: returns a row of the plane.
func readSamples[T losslessvideo.Sample](data []byte, isStored bool, depth, height int, table *losslessvideo.Table[T], row func(y int) []T) bool {
	r := bitio.NewReader(data)
	if isStored && r.Left() < depth*len(row(0))*height {
		return false
	}
	margin := 3
	if depth == 8 {
		margin = 7
	}
	for y := range height {
		row := row(y)
		if isStored {
			for x := range row {
				row[x] = T(r.Bits(depth))
			}
		} else if !table.ReadRow(&r, row, margin) {
			return false
		}
	}
	return true
}

// predict adds the prediction to the differences of a slice.
//
// Parameters:
//   - predictor: the prediction. An unknown value has no effect.
//   - step: the distance from a row to the row for its prediction.
//   - height: the number of rows.
//   - mask: the bits that a sample can have.
//   - row: returns a row of the plane.
func predict[T losslessvideo.Sample](predictor, step, height int, mask T, row func(y int) []T) {
	if predictor < predictLeft || predictor > predictMedian {
		return
	}
	for y := range min(step, height) {
		losslessvideo.AddLeft(row(y), row(y), 0, mask)
	}
	wrap := -1 // Only samples with 8 bits have a gradient that wraps.
	if mask == 0xff {
		wrap = 0xff
	}
	for y := step; y < height; y++ {
		row, above := row(y), row(y-step)
		switch predictor {
		case predictLeft:
			losslessvideo.AddLeft(row, row, above[0], mask)
		case predictGradient:
			losslessvideo.AddGradient(row, above, row, 0, mask)
		case predictMedian:
			losslessvideo.AddMedian(row, above, row, &losslessvideo.Neighbors[T]{}, mask, wrap)
		}
	}
}
