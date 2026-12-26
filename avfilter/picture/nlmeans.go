// removal of noise with the mean value of similar areas
// Copyright (c) 2016 Clément Bœsch <u pkh me>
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

// Ported to Go from libavfilter/vf_nlmeans.c and libavfilter/vf_nlmeans_init.h in FFmpeg 9.1.

package picture

import (
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "nlmeans", Description: "Non-local means denoiser.", Options: []string{"s", "p", "pc", "r", "rc"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return newAreaMeans(c, o), nil
		},
	})
}

// areaMeans replaces each pixel with a mean value of the pixels near it. A pixel has a large weight if the area around it is similar.
type areaMeans struct {
	pixels.FormatFilter
	settings [2]areaSettings // For luma and for chroma.
	weights  []float32       // The weight for each sum of the squared differences of two areas. The last weight is 0.

	source     []uint8 // The plane with a border.
	columns    []uint32
	sum, total []float32
}

// areaSettings are the settings for a plane.
type areaSettings struct {
	patch    int // Half of the size of the areas to compare.
	research int // The largest distance to a pixel in the mean value.
}

// newAreaMeans makes the filter.
//
// Parameters:
//   - c: the context of the filter.
//   - o: the options.
func newAreaMeans(c *avfilter.Context, o *avutil.Options) *areaMeans {
	m := &areaMeans{FormatFilter: pixels.NewFormatFilter(c, "yuv410p yuv411p yuv420p yuv422p yuv440p yuv444p yuvj444p yuvj440p yuvj422p yuvj420p yuvj411p gray gbrp")}
	strength := float64(o.Float("s", 1, 1, 30) * 10)
	scale := 1 / float64(strength*strength)
	m.weights = make([]float32, int(libm.Log(255)/scale)+1)
	for i := range m.weights[:len(m.weights)-1] {
		m.weights[i] = float32(libm.Exp(-float64(i) * scale))
	}
	// half returns half of a size. FFmpeg makes each size odd.
	half := func(name string, value int) int { return o.Int(name, value, 0, 99) / 2 }
	luma := areaSettings{patch: half("p", 7), research: half("r", 15)}
	chroma := areaSettings{patch: half("pc", 0), research: half("rc", 0)}
	if o.Int("pc", 0, 0, 99) == 0 {
		chroma.patch = luma.patch
	}
	if o.Int("rc", 0, 0, 99) == 0 {
		chroma.research = luma.research
	}
	m.settings = [2]areaSettings{luma, chroma}
	return m
}

// FilterFrame implements [avfilter.FrameFilter].
func (m *areaMeans) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Edit(m.Context, frame, func(frame *avutil.Frame) {
		for plane, rows := range pixels.PlaneRows(frame) {
			m.filterPlane(rows, m.settings[min(plane, 1)])
		}
	})
}

// filterPlane changes a plane.
//
// Parameters:
//   - rows: the plane.
//   - settings: the settings for the plane.
func (m *areaMeans) filterPlane(rows pixels.RowSet, settings areaSettings) {
	patch, research := settings.patch, settings.research
	border := patch + research
	stride := rows.Width + 2*border
	m.extend(rows, border)
	if size := rows.Width * rows.Height; len(m.sum) < size {
		m.sum, m.total = make([]float32, size), make([]float32, size)
	}
	clear(m.sum)
	clear(m.total)
	if len(m.columns) < stride {
		m.columns = make([]uint32, stride)
	}
	// start returns the pixels from the column x-patch of a row. The parameters are for the source without a border.
	start := func(x, y int) []uint8 { return m.source[(y+border)*stride+x+research:] }
	for offsetY := -research; offsetY <= research; offsetY++ {
		for offsetX := -research; offsetX <= research; offsetX++ {
			if offsetX == 0 && offsetY == 0 {
				continue
			}
			// The mean value contains only the pixels in the picture.
			first, end := max(0, -offsetX), min(rows.Width, rows.Width-offsetX)
			if first >= end {
				continue
			}
			columns := m.columns[:end-first+2*patch]
			clear(columns)
			top := max(0, -offsetY)
			for y := top - patch; y < top+patch; y++ {
				moveSquares.Best(columns, start(first, y), start(first+offsetX, y+offsetY), nil, nil)
			}
			for y := top; y < min(rows.Height, rows.Height-offsetY); y++ {
				var oldA, oldB []uint8
				if y > top {
					oldA, oldB = start(first, y-patch-1), start(first+offsetX, y-patch-1+offsetY)
				}
				moveSquares.Best(columns, start(first, y+patch), start(first+offsetX, y+patch+offsetY), oldA, oldB)
				i := y*rows.Width + first
				addSimilar(m.sum[i:][:end-first], m.total[i:], start(first+offsetX+patch, y+offsetY), columns, m.weights)
			}
		}
	}
	for y := range rows.Height {
		row, sum, total := rows.Row(y), m.sum[y*rows.Width:], m.total[y*rows.Width:]
		for x, v := range row {
			row[x] = uint8(min(float32(sum[x]+float32(v))/float32(total[x]+1)+0.5, 255))
		}
	}
}

// extend copies a plane to the source and repeats the pixels at the borders.
//
// Parameters:
//   - rows: the plane.
//   - border: the size of the border.
func (m *areaMeans) extend(rows pixels.RowSet, border int) {
	stride := rows.Width + 2*border
	if size := stride * (rows.Height + 2*border); len(m.source) < size {
		m.source = make([]uint8, size)
	}
	for y := range rows.Height + 2*border {
		src, dst := rows.Row(min(max(y-border, 0), rows.Height-1)), m.source[y*stride:][:stride]
		fillRow(dst[:border], src[0])
		copy(dst[border:], src)
		fillRow(dst[border+rows.Width:], src[rows.Width-1])
	}
}

// moveSquares moves the area of the sums one row down. It has a version with vectors.
var moveSquares = kernel.New(moveSquaresPlain)

// moveSquaresPlain adds the squared differences of two rows to the sums, and removes those of two other rows.
//
// Parameters:
//   - sums: the sum for each column.
//   - a, b: the rows to add.
//   - oldA, oldB: the rows to remove, or nil.
func moveSquaresPlain(sums []uint32, a, b, oldA, oldB []uint8) {
	a, b = a[:len(sums)], b[:len(sums)]
	for x := range sums {
		difference := int32(a[x]) - int32(b[x])
		sums[x] += uint32(difference * difference)
	}
	if oldA == nil {
		return
	}
	oldA, oldB = oldA[:len(sums)], oldB[:len(sums)]
	for x := range sums {
		difference := int32(oldA[x]) - int32(oldB[x])
		sums[x] -= uint32(difference * difference)
	}
}

// addSimilar adds the pixels of a row to the mean values.
//
// Parameters:
//   - sum: the sums of the pixels multiplied by their weights.
//   - total: the sums of the weights.
//   - pixels: the pixels to add.
//   - columns: the squared differences for each column of the areas.
//   - weights: the weight for each sum. The last weight is for all larger sums.
func addSimilar(sum, total []float32, pixels []uint8, columns []uint32, weights []float32) {
	width := len(columns) - len(sum) // This is the width of an area without one column.
	total, pixels = total[:len(sum)], pixels[:len(sum)]
	added, removed := columns[width:][:len(sum)], columns[:len(sum)]
	area := uint32(0)
	for _, v := range columns[:width] {
		area += v
	}
	last := uint(len(weights) - 1)
	for x := range sum {
		area += added[x]
		if i := uint(area); i < last {
			weight := weights[i]
			total[x] += weight
			sum[x] += float32(weight * float32(pixels[x]))
		}
		area -= removed[x]
	}
}
