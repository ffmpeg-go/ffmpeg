// The filter estdif.
// Copyright (c) 2021 Paul B Mahol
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

// Ported to Go from libavfilter/vf_estdif.c in FFmpeg 9.1.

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
		Name: "estdif", Description: "Apply Edge Slope Tracing deinterlace.",
		Options: []string{"mode", "parity", "deint", "rslope", "redge", "ecost", "mcost", "dcost", "interp"},
		Inputs:  avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.InternalTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &slopeTracer{
				fieldSettings: newFieldSettings(c, o, fieldFormats, readFieldMode(o)),
				slopeSettings: slopeSettings{
					slopes: o.Int("rslope", 1, 1, 15), edge: o.Int("redge", 2, 0, 15),
					edgeCost: o.Int("ecost", 2, 0, 50), middleCost: o.Int("mcost", 1, 0, 50), distanceCost: o.Int("dcost", 1, 0, 50),
					points: o.NamedInt("interp", 1, 0, 2, map[string]int{"2p": 0, "4p": 1, "6p": 2}),
				},
			}, nil
		},
	})
}

// slopeSettings has the options for the search of the direction of an edge.
type slopeSettings struct {
	slopes       int // The number of directions on each side of the last direction that the filter examines.
	edge         int // The number of values on each side of a value that the filter compares.
	edgeCost     int // The factor for the difference of the values.
	middleCost   int // The factor for the difference between the mean value and the values above and below.
	distanceCost int // The factor for the slope.
	points       int // The interpolation: 0 for two rows, 1 for four rows and 2 for six rows.
}

// slopeTracer calculates the missing rows from only one field. It follows the direction of the edges along a row.
type slopeTracer struct {
	fieldSettings
	slopeSettings
	last  *avutil.Frame // The filter sends a picture only after it has the time of the next one.
	ended bool
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (s *slopeTracer) ConfigureOutput(out *avfilter.Link) error {
	if s.Context.Inputs[0].Height < 3 {
		return errors.New("the picture must have a minimum of 3 rows")
	}
	s.configureTimes(out)
	return nil
}

// Close implements [avfilter.Closer].
func (s *slopeTracer) Close() {
	if s.last != nil {
		s.last.Release()
		s.last = nil
	}
}

// FilterFrame implements [avfilter.FrameFilter].
func (s *slopeTracer) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	last := s.last
	s.last = frame
	if last == nil {
		return nil
	}
	if s.passes(last) {
		last.PTS, last.Duration = 2*last.PTS, 2*last.Duration
		return s.Context.Outputs[0].Push(last)
	}
	defer last.Release()
	duration := last.Duration
	if !s.eachField {
		duration *= 2
	}
	err := s.send(last, false, 2*last.PTS, duration)
	if err != nil || !s.eachField {
		return err
	}
	return s.send(last, true, last.PTS+frame.PTS, frame.Duration)
}

// RequestFrame implements [avfilter.Requester].
func (s *slopeTracer) RequestFrame(out *avfilter.Link) error {
	if s.ended {
		return io.EOF
	}
	in := s.Context.Inputs[0]
	err := in.RequestFrame()
	if err != io.EOF || s.last == nil {
		return err
	}
	next := s.last.Share()
	next.PTS += avutil.RescaleTime(1, out.FrameRate.Inverse(), out.TimeBase)
	s.ended = true
	return s.FilterFrame(in, next)
}

// send makes a full picture from one field.
//
// Parameters:
//   - frame: the picture that has the field.
//   - second: use the second field, not the first one.
//   - pts, duration: the time and the duration of the new picture.
func (s *slopeTracer) send(frame *avutil.Frame, second bool, pts, duration int64) error {
	link := s.Context.Outputs[0]
	out, err := link.NewVideoFrame()
	if err != nil {
		return err
	}
	out.CopyProperties(frame)
	out.Interlaced, out.PTS, out.Duration = false, pts, duration
	copied := s.firstRow(frame, second)
	sources, depth := pixels.PlaneRows(frame), frame.PixelFormat.Descriptor().Component[0].Depth
	for plane, dst := range pixels.PlaneRows(out) {
		if depth > 8 {
			interpolateField[uint16](&s.slopeSettings, dst, sources[plane], copied, depth)
		} else {
			interpolateField[uint8](&s.slopeSettings, dst, sources[plane], copied, depth)
		}
	}
	return link.Push(out)
}

// interpolateField writes a plane. It copies the rows of one field and calculates the other rows.
//
// Parameters:
//   - s: the settings.
//   - dst: receives the plane.
//   - src: the plane with the two fields.
//   - copied: the first row to copy, 0 or 1.
//   - depth: the number of bits in a value.
func interpolateField[T uint8 | uint16](s *slopeSettings, dst, src pixels.RowSet, copied, depth int) {
	rows := slopeRows[T]{slopeSettings: s, costs: make([][]int32, 4*s.slopes+1)}
	for y := range dst.Height {
		if y&1 == copied {
			copy(dst.Row(y), src.Row(y))
			continue
		}
		for i := range rows.above {
			// The nearest row of the field replaces a row outside the picture.
			above, below := y-1-2*i, y+1+2*i
			for above < 0 {
				above += 2
			}
			for below >= dst.Height {
				below -= 2
			}
			rows.above[i], rows.below[i] = avutil.View[T](src.Row(above)), avutil.View[T](src.Row(below))
		}
		rows.trace(avutil.View[T](dst.Row(y)), 1<<depth-1)
	}
}

// slopeRows has the three rows above and the three rows below a missing row. The first one is the nearest.
type slopeRows[T uint8 | uint16] struct {
	*slopeSettings
	above, below [3][]T
	costs        [][]int32 // For each of the usual directions, the costs of all values of the row. A list is empty before its first use.
	differences  []int32   // The differences for one direction.
}

// trace calculates the missing row.
//
// Parameters:
//   - dst: receives the row.
//   - limit: the largest value.
func (r *slopeRows[T]) trace(dst []T, limit int) {
	for i := range r.costs {
		r.costs[i] = r.costs[i][:0]
	}
	slope := 0
	for x := range dst {
		best, lowest := slope, int32(math.MaxInt32)
		// If the last direction is not near the vertical one, the filter also examines the directions near the vertical one.
		if slope < -r.slopes || slope > r.slopes {
			for i := -r.slopes; i <= r.slopes; i++ {
				if cost := r.cost(x, i); cost < lowest {
					lowest, best = cost, i
				}
			}
		}
		for i := slope - r.slopes; i <= slope+r.slopes; i++ {
			if cost := r.cost(x, i); cost < lowest {
				lowest, best = cost, i
			}
		}
		slope = best
		dst[x] = T(min(max(r.interpolate(x, slope), 0), limit))
	}
}

// pair returns the sum of a value above and of the opposite value below.
//
// Parameters:
//   - row: the index of the two rows.
//   - x: the position.
//   - shift: the distance from x to the value above.
func (r *slopeRows[T]) pair(row, x, shift int) int {
	above, below := r.above[row], r.below[row]
	last := len(above) - 1
	return int(above[min(max(x+shift, 0), last)]) + int(below[min(max(x-shift, 0), last)])
}

// interpolate calculates a value from the values along a direction.
//
// Parameters:
//   - x: the position.
//   - slope: the direction.
func (r *slopeRows[T]) interpolate(x, slope int) int {
	near := r.pair(0, x, slope)
	switch r.points {
	case 0:
		return (near + 1) >> 1
	case 1:
		return (9*near - r.pair(1, x, 3*slope) + 8) >> 4
	default:
		return (20*near - 5*r.pair(1, x, 3*slope) + r.pair(2, x, 5*slope) + 16) >> 5
	}
}

// cost compares the rows along a direction. The result is small if the picture has an edge in this direction.
//
// Parameters:
//   - x: the position.
//   - slope: the direction.
func (r *slopeRows[T]) cost(x, slope int) int32 {
	index := slope + len(r.costs)/2
	if index < 0 || index >= len(r.costs) {
		sum := int32(0)
		for i := x - r.edge; i <= x+r.edge; i++ {
			sum += r.difference(i, slope)
		}
		return r.total(x, slope, sum)
	}
	if len(r.costs[index]) == 0 {
		r.costs[index] = r.appendCosts(r.costs[index], slope)
	}
	return r.costs[index][x]
}

// difference compares the four nearest rows of the field at one position.
//
// Parameters:
//   - x: the position. It can be outside the picture.
//   - slope: the direction.
func (r *slopeRows[T]) difference(x, slope int) int32 {
	last := len(r.above[0]) - 1
	high, low := min(max(x+slope, 0), last), min(max(x-slope, 0), last)
	return distance(int32(r.above[0][high]), int32(r.below[0][low])) + distance(int32(r.above[1][high]), int32(r.above[0][low])) +
		distance(int32(r.below[0][high]), int32(r.below[1][low]))
}

// total adds the three parts of a cost.
//
// Parameters:
//   - x: the position.
//   - slope: the direction.
//   - sum: the sum of the differences near the position.
func (r *slopeRows[T]) total(x, slope int, sum int32) int32 {
	middle := int32(r.pair(0, x, slope)+1) >> 1
	return int32(r.edgeCost)*sum + int32(r.middleCost)*(distance(int32(r.above[0][x]), middle)+distance(int32(r.below[0][x]), middle)) +
		int32(r.distanceCost*max(slope, -slope))
}

// appendCosts calculates the costs of all values of the row for one direction. Adjacent values have almost the same
// differences. Thus each sum starts from the sum before it.
//
// Parameters:
//   - costs: receives the costs.
//   - slope: the direction.
func (r *slopeRows[T]) appendCosts(costs []int32, slope int) []int32 {
	r.differences = r.differences[:0]
	width, size := len(r.above[0]), 2*r.edge+1
	first := min(max(slope, -slope), width)
	end := max(first, width-first)
	for x := -r.edge; x < first; x++ {
		r.differences = append(r.differences, r.difference(x, slope))
	}
	if first < end {
		// These are the positions where all values are in the picture. Thus the loop needs no limits.
		count, high, low := end-first, first+slope, first-slope
		aboveHigh, farAboveHigh, belowHigh := r.above[0][high:][:count], r.above[1][high:][:count], r.below[0][high:][:count]
		aboveLow, belowLow, farBelowLow := r.above[0][low:][:count], r.below[0][low:][:count], r.below[1][low:][:count]
		for i := range count {
			r.differences = append(r.differences, distance(int32(aboveHigh[i]), int32(belowLow[i]))+
				distance(int32(farAboveHigh[i]), int32(aboveLow[i]))+distance(int32(belowHigh[i]), int32(farBelowLow[i])))
		}
	}
	for x := end; x < width+r.edge; x++ {
		r.differences = append(r.differences, r.difference(x, slope))
	}
	sum := int32(0)
	for _, v := range r.differences[:size-1] {
		sum += v
	}
	for x := range width {
		sum += r.differences[x+size-1]
		costs = append(costs, r.total(x, slope, sum))
		sum -= r.differences[x]
	}
	return costs
}
