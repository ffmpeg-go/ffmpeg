// filters that compare each value with its neighbors
// Copyright (c) 2012-2013 Oka Motofumi (chikuzen.mo at gmail dot com)
// Copyright (c) 2015 Paul B Mahol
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

// Ported to Go from libavfilter/vf_neighbor.c in FFmpeg 9.1.

package picture

import (
	"fmt"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	registerMorphology("erosion", "Apply erosion effect.", smallest, true)
	registerMorphology("dilation", "Apply dilation effect.", largest, true)
	registerMorphology("deflate", "Apply deflate effect.", decreaseToMean, false)
	registerMorphology("inflate", "Apply inflate effect.", increaseToMean, false)
}

// These functions have versions with vectors.
var (
	smallest       = kernel.New(smallestPlain)
	largest        = kernel.New(largestPlain)
	decreaseToMean = kernel.New(decreasePlain)
	increaseToMean = kernel.New(increasePlain)
)

// neighborFunction calculates a row from the values and their neighbors.
//
// Parameters:
//   - dst: receives the values.
//   - center: the values.
//   - around: the selected neighbors of each value.
//   - threshold: the largest change of a value.
//   - limit: the largest value.
type neighborFunction = func(dst, center []uint16, around [][]uint16, threshold, limit int)

// morphology is a filter that compares each value with its eight neighbors.
type morphology struct {
	pixels.FormatFilter
	calculate  *kernel.Table[neighborFunction]
	neighbors  int    // The bit with the index of a neighbor selects it. The order is from the top left to the bottom right.
	thresholds [4]int // The largest change for each plane.
}

// registerMorphology adds a filter that compares each value with its neighbors.
//
// Parameters:
//   - name, description: the texts for the user.
//   - calculate: the function of the filter.
//   - selectable: the user can select the neighbors.
func registerMorphology(name, description string, calculate *kernel.Table[neighborFunction], selectable bool) {
	var options []string
	if selectable {
		options = []string{"coordinates"}
	}
	for plane := range 4 {
		options = append(options, fmt.Sprint("threshold", plane))
	}
	avfilter.Register(&avfilter.Descriptor{
		Name: name, Description: description, Options: options,
		Commands: avfilter.AllOptions,
		Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			m := &morphology{FormatFilter: pixels.NewFormatFilter(c, blurFormats), calculate: calculate, neighbors: 255}
			if selectable {
				m.neighbors = o.Int("coordinates", 255, 0, 255)
			}
			for plane := range m.thresholds {
				m.thresholds[plane] = o.Int(fmt.Sprint("threshold", plane), 65535, 0, 65535)
			}
			return m, nil
		},
	})
}

// FilterFrame implements [avfilter.FrameFilter].
func (m *morphology) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Replace(m.Context, frame, func(out *avutil.Frame) {
		d := frame.PixelFormat.Descriptor()
		limit := 1<<d.Component[0].Depth - 1
		for plane, threshold := range m.thresholds[:d.Planes()] {
			if threshold == 0 {
				continue
			}
			around := make([][]uint16, 0, 8)
			neighborhood{across: 1, down: 1, repeat: true}.each(out, frame, plane, func(dst []uint16, rows [][]uint16) {
				around = around[:0]
				for i := range 9 {
					// The index 4 is the value itself.
					if i != 4 && m.neighbors>>(i-i/5)&1 != 0 {
						around = append(around, rows[i/3][i%3:][:len(dst)])
					}
				}
				m.calculate.Best(dst, rows[1][1:][:len(dst)], around, threshold, limit)
			})
		}
	})
}

// smallestPlain selects the smallest value. Refer to [neighborFunction].
func smallestPlain(dst, center []uint16, around [][]uint16, threshold, _ int) {
	for x, v := range center {
		result := v
		for _, row := range around {
			result = min(result, row[x])
		}
		dst[x] = max(result, uint16(max(int(v)-threshold, 0)))
	}
}

// largestPlain selects the largest value. Refer to [neighborFunction].
func largestPlain(dst, center []uint16, around [][]uint16, threshold, limit int) {
	for x, v := range center {
		result := v
		for _, row := range around {
			result = max(result, row[x])
		}
		dst[x] = min(result, uint16(min(int(v)+threshold, limit)))
	}
}

// meanOf returns the mean value of the neighbors.
//
// Parameters:
//   - around: the neighbors.
//   - x: the position.
func meanOf(around [][]uint16, x int) uint16 {
	sum := 0
	for _, row := range around {
		sum += int(row[x])
	}
	return uint16(sum / 8)
}

// decreasePlain replaces the values that are larger than the mean value of their neighbors. Refer to [neighborFunction].
func decreasePlain(dst, center []uint16, around [][]uint16, threshold, _ int) {
	for x, v := range center {
		dst[x] = max(min(meanOf(around, x), v), uint16(max(int(v)-threshold, 0)))
	}
}

// increasePlain replaces the values that are smaller than the mean value of their neighbors. Refer to [neighborFunction].
func increasePlain(dst, center []uint16, around [][]uint16, threshold, limit int) {
	for x, v := range center {
		dst[x] = min(max(meanOf(around, x), v), uint16(min(int(v)+threshold, limit)))
	}
}
