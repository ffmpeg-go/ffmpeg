// The filter mestimate.
// Copyright (c) 2016 Davinder Singh (DSM_)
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

// Ported to Go from libavfilter/vf_mestimate.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "mestimate", Description: "Generate motion vectors.", Options: []string{"method", "mb_size", "search_param"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &motionEstimator{
				FormatFilter: pixels.NewFormatFilter(c, pixels.YUVFormats8+"yuvj411p gray"),
				method:       o.NamedInt("method", 1, 1, 9, searchNames), size: o.Int("mb_size", 16, 8, math.MaxInt32), reach: o.Int("search_param", 7, 4, math.MaxInt32),
			}, nil
		},
	})
}

// motionEstimator adds the movement of each block to the information of the frames. It does not change the pictures.
type motionEstimator struct {
	pixels.FormatFilter
	method, size, reach int

	search *motionSearch
	// tables contains the movements in the new frame and in the two frames before it, first from the past and then from the future.
	tables          [3][2]motionTable
	last, now, next *avutil.Frame
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (m *motionEstimator) ConfigureOutput(*avfilter.Link) error {
	in := m.Context.Inputs[0]
	m.search = newMotionSearch(in.Width, in.Height, m.size, m.reach)
	columns, rows := in.Width/m.search.size, in.Height/m.search.size
	if columns == 0 || rows == 0 {
		return errors.New("the picture is smaller than a block")
	}
	for i := range m.tables {
		m.tables[i] = [2]motionTable{newMotionTable(columns, rows), newMotionTable(columns, rows)}
	}
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (m *motionEstimator) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	if frame.PTS == avutil.NoTimestamp {
		return m.Context.Outputs[0].Push(frame)
	}
	return m.advance(frame)
}

// RequestFrame implements [avfilter.Requester].
func (m *motionEstimator) RequestFrame(*avfilter.Link) error {
	err := m.Context.Inputs[0].RequestFrame()
	if err != io.EOF || m.next == nil {
		return err
	}
	return m.advance(nil)
}

// advance moves to the next frame and sends the frame before it.
//
// Parameters:
//   - frame: the next frame, or nil at the end.
func (m *motionEstimator) advance(frame *avutil.Frame) error {
	if m.last != nil {
		m.last.Release()
	}
	m.last, m.now, m.next = m.now, m.next, frame
	for direction := range m.tables[0] {
		// Only some methods calculate a new table.
		copy(m.tables[2][direction].moves, m.tables[1][direction].moves)
		copy(m.tables[1][direction].moves, m.tables[0][direction].moves)
	}
	if m.now == nil {
		m.now = frame.Share()
	}
	if m.last == nil {
		return nil
	}
	vectors := &avutil.MotionVectors{}
	for direction, other := range [2]*avutil.Frame{m.last, m.next} {
		if other != nil { // The last frame has no future.
			m.estimate(vectors, other, direction)
		}
	}
	out := m.now.Share()
	out.SideData = avutil.SetFrameData(out.SideData, vectors)
	return m.Context.Outputs[0].Push(out)
}

// estimate finds the movement of all blocks.
//
// Parameters:
//   - result: the function adds the movements to this list.
//   - other: the frame to compare with the current frame.
//   - direction: 0 if the other frame is from the past, 1 if it is from the future.
func (m *motionEstimator) estimate(result *avutil.MotionVectors, other *avutil.Frame, direction int) {
	s, method := m.search, searchMethods[m.method]
	s.compare(pixels.PlaneRows(m.now)[0], pixels.PlaneRows(other)[0])
	table := &m.tables[0][direction]
	center := position{s.size / 2, s.size / 2}
	for y := range table.rows {
		for x := range table.columns {
			block := position{x * s.size, y * s.size}
			if m.method >= searchZones {
				s.guessFromPicture(table, x, y, m.method == searchHexagons)
			}
			if m.method == searchZones {
				s.guessFromHistory(&m.tables[1][direction], &m.tables[2][direction], x, y)
			}
			found := s.find(block, method)
			if m.method >= searchZones {
				*table.at(x, y) = found.subtract(block)
			}
			from, to := found.add(center), block.add(center)
			result.Vectors = append(result.Vectors, avutil.MotionVector{
				Future: direction == 1, Width: s.size, Height: s.size, FromX: from.x, FromY: from.y, ToX: to.x, ToY: to.y,
			})
		}
	}
}

// Close implements [avfilter.Closer].
func (m *motionEstimator) Close() {
	for _, frame := range []*avutil.Frame{m.last, m.now, m.next} {
		if frame != nil {
			frame.Release()
		}
	}
	m.last, m.now, m.next = nil, nil, nil
}
