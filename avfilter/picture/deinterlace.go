// filters that make full pictures from the fields of interlaced pictures
// Copyright (c) 2006-2011 Michael Niedermayer <michaelni@gmx.at>
// Copyright (c) 2010 James Darnley <james.darnley@gmail.com>
// Copyright (c) 2016 Thomas Mundt <thomas.mundt@hr.de>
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

// Ported to Go from libavfilter/yadif_common.c, libavfilter/vf_yadif.c, libavfilter/vf_bwdif.c and libavfilter/bwdifdsp.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"io"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/captions"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	register := func(name string, modes map[string]int, mode int, create func(mode int) rowFilter) {
		avfilter.Register(&avfilter.Descriptor{
			Name: name, Description: "Deinterlace the input image.", Options: []string{"mode", "parity", "deint"},
			Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.InternalTimeline,
			New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
				mode := o.NamedInt("mode", mode, 0, len(modes)-1, modes)
				return &deinterlacer{fieldSettings: newFieldSettings(c, o, adaptiveFormats, mode&1 != 0), rowFilter: create(mode), scalesDurations: true}, nil
			},
		})
	}
	register("yadif", map[string]int{
		"send_frame": 0, "send_field": 1, "send_frame_nospatial": 2, "send_field_nospatial": 3,
	}, 0, func(mode int) rowFilter { return yadif{noSpatial: mode&2 != 0} })
	register("bwdif", map[string]int{"send_frame": 0, "send_field": 1}, 1, func(int) rowFilter { return bwdif{} })
}

// adaptiveFormats are the pixel formats of the filters yadif and bwdif.
const adaptiveFormats = pixels.YUVFormats8 + "yuvj411p " + pixels.YUVFormats16 + "yuva420p9 yuva422p9 yuva444p9 yuva420p10 yuva422p10 yuva444p10 " +
	"yuva420p16 yuva422p16 yuva444p16 gbrp gbrp9 gbrp10 gbrp12 gbrp14 gbrp16 gbrap gbrap16 gray gray16"

// fieldSettings has the options that all filters for interlaced pictures have.
type fieldSettings struct {
	pixels.FormatFilter
	eachField      bool // Send a frame for each field, not for each frame.
	parity         int  // The first field: 0 for the top field, 1 for the bottom field, and -1 if the frame tells it.
	onlyInterlaced bool // Do not change the frames without the mark for interlaced pictures.
}

// newFieldSettings reads the options.
//
// Parameters:
//   - c: the context of the filter.
//   - o: the options.
//   - formats: the names of the pixel formats, with spaces between them.
//   - eachField: refer to [fieldSettings].
func newFieldSettings(c *avfilter.Context, o *avutil.Options, formats string, eachField bool) fieldSettings {
	return fieldSettings{
		FormatFilter: pixels.NewFormatFilter(c, formats), eachField: eachField,
		parity:         o.NamedInt("parity", -1, -1, 1, map[string]int{"tff": 0, "bff": 1, "auto": -1}),
		onlyInterlaced: o.NamedInt("deint", 0, 0, 1, map[string]int{"all": 0, "interlaced": 1}) == 1,
	}
}

// configureTimes sets the time base and the frame rate of the output. The times of the output have two times the resolution
// of the input, because a field can be between two frames.
//
// Parameters:
//   - out: the output.
func (f *fieldSettings) configureTimes(out *avfilter.Link) {
	in := f.Context.Inputs[0]
	out.TimeBase = in.TimeBase.Mul(avutil.Rational{Num: 1, Den: 2})
	out.FrameRate = in.FrameRate
	if f.eachField {
		out.FrameRate = in.FrameRate.Mul(avutil.Rational{Num: 2, Den: 1})
	}
}

// passes tells if the filter must not change a frame.
//
// Parameters:
//   - frame: the frame.
func (f *fieldSettings) passes(frame *avutil.Frame) bool {
	return f.Context.Disabled || f.onlyInterlaced && !frame.Interlaced
}

// firstRow returns the index of the first row of a field. The result is 0 for the top field and 1 for the bottom field.
//
// Parameters:
//   - frame: the picture that has the field.
//   - second: use the second field, not the first one.
func (f *fieldSettings) firstRow(frame *avutil.Frame, second bool) int {
	topFirst := f.parity == 0
	if f.parity < 0 {
		topFirst = !frame.Interlaced || frame.TopFieldFirst
	}
	if topFirst == second {
		return 1
	}
	return 0
}

// deinterlacer is the common part of the filters. It keeps three pictures and calculates the missing rows of the one in
// the middle. The filters are different only in the calculation for a row.
type deinterlacer struct {
	fieldSettings
	rowFilter
	scalesDurations bool // Convert the duration of a frame to the time base of the output. Also put the correct quantity of captions in the frames. Only w3fdif does not do this.

	previous, current, next *avutil.Frame
	pending                 bool // The filter must send the second field of the current picture.
	ending                  bool // The current picture is the last one.
	captions                *captions.Queue
	rows                    fieldRows
	buffer                  []uint16         // The memory for the rows, if the program converts them.
	converted               [3][rowSlots]int // The positions of the rows in the buffer for each picture, or -1.
}

// rowFilter calculates the missing rows of a picture.
type rowFilter interface {
	// checkSize returns an error if the planes are too small.
	checkSize(in *avfilter.Link) error
	// filterRow calculates one row.
	filterRow(dst []uint16, r *fieldRows)
}

// fieldRows has the rows near a missing row. The values always have 16 bits.
type fieldRows struct {
	y, height int  // The index of the missing row and the number of rows.
	limit     int  // The largest value of the format.
	last      bool // The field is the first or the last one of the video.

	// These are the rows directly above and below in the previous, the current and the next picture. At the edge of the
	// picture, the two rows are the same.
	above, below [3][]uint16
	// These are the rows at the distances -4, -2, 0, 2 and 4 in the two pictures with the field of the missing row. A
	// row outside of the picture is nil.
	same [2][5][]uint16
	// These are the rows of the current picture at the distance 3. At the edge, they are the nearest rows.
	farAbove, farBelow []uint16
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (d *deinterlacer) ConfigureOutput(out *avfilter.Link) error {
	in := d.Context.Inputs[0]
	d.configureTimes(out)
	d.buffer = make([]uint16, fieldRowCount*in.Width)
	if d.scalesDurations {
		d.captions = captions.NewQueue(out.FrameRate)
	}
	return d.checkSize(in)
}

// Close implements [avfilter.Closer].
func (d *deinterlacer) Close() {
	for _, frame := range []*avutil.Frame{d.previous, d.current, d.next} {
		if frame != nil {
			frame.Release()
		}
	}
	d.previous, d.current, d.next = nil, nil, nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (d *deinterlacer) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	d.captions.Take(frame)
	if d.pending {
		if err := d.send(true); err != nil {
			frame.Release()
			return err
		}
	}
	if d.previous != nil {
		d.previous.Release()
	}
	d.previous, d.current, d.next = d.current, d.next, frame
	if d.current == nil {
		d.current = frame.Share()
		d.rows.last = true
	}
	if d.previous == nil {
		return nil
	}
	if !d.passes(d.current) {
		return d.send(false)
	}
	d.previous.Release()
	d.previous = nil
	out := d.current.Share()
	if out.PTS != avutil.NoTimestamp {
		out.PTS *= 2
	}
	if d.scalesDurations {
		out.Duration *= 2
	}
	d.captions.Give(out)
	return d.Context.Outputs[0].Push(out)
}

// RequestFrame implements [avfilter.Requester].
func (d *deinterlacer) RequestFrame(*avfilter.Link) error {
	if d.pending {
		return d.send(true)
	}
	if d.ending {
		return io.EOF
	}
	in := d.Context.Inputs[0]
	err := in.RequestFrame()
	if err != io.EOF || d.current == nil {
		return err
	}
	// The last picture has no next picture. Thus the filter uses the last picture two times.
	next := d.next.Share()
	if next.PTS != avutil.NoTimestamp && d.current.PTS != avutil.NoTimestamp {
		next.PTS = 2*next.PTS - d.current.PTS
	}
	d.ending = true
	return d.FilterFrame(in, next)
}

// send makes a full picture from one field of the current picture.
//
// Parameters:
//   - second: use the second field, not the first one.
func (d *deinterlacer) send(second bool) error {
	out, err := d.Context.Outputs[0].NewVideoFrame()
	if err != nil {
		return err
	}
	out.CopyProperties(d.current)
	out.Interlaced = false
	if out.PTS != avutil.NoTimestamp {
		out.PTS *= 2
	}
	if !d.eachField && d.scalesDurations {
		out.Duration *= 2
	}
	if second {
		out.PTS = avutil.NoTimestamp
		if d.current.PTS != avutil.NoTimestamp && d.next.PTS != avutil.NoTimestamp {
			out.PTS = d.current.PTS + d.next.PTS
		}
		d.rows.last = d.rows.last || d.ending
	}
	d.draw(out, d.firstRow(d.current, second), second)
	d.rows.last = false
	d.pending = d.eachField && !second
	d.captions.Give(out)
	return d.Context.Outputs[0].Push(out)
}

// draw writes the picture. It copies the rows of one field and calculates the other rows.
//
// Parameters:
//   - out: receives the picture.
//   - copied: the first row to copy. It is 0 for the top field and 1 for the bottom field.
//   - second: the field is the second one of the current picture.
func (d *deinterlacer) draw(out *avutil.Frame, copied int, second bool) {
	depth := out.PixelFormat.Descriptor().Component[0].Depth
	for plane := range out.Data {
		width, height := pixels.PlaneSize(out, plane)
		for i := range d.converted {
			for slot := range d.converted[i] {
				d.converted[i][slot] = -1
			}
		}
		for y := range height {
			dst := out.Data[plane][y*out.Linesize[plane]:]
			switch {
			case y&1 == copied:
				copy(dst[:width*((depth+7)/8)], d.current.Data[plane][y*d.current.Linesize[plane]:])
			case depth > 8:
				d.filterRow(avutil.View[uint16](dst)[:width], d.collect(plane, y, width, height, depth, second))
			default:
				row := d.buffer[:width]
				d.filterRow(row, d.collect(plane, y, width, height, depth, second))
				narrow.Best(dst[:width], row)
			}
		}
	}
}

// The program keeps the converted rows, because it uses each row for many rows of the result. It needs the rows with a
// maximum distance of four. Thus the low bits of the position select the memory for a row.
const (
	rowSlots      = 16
	fieldRowCount = 1 + 3*rowSlots // One more row is for the result.
)

// collect gets the rows near a missing row. If the values have 8 bits, it converts them.
//
// Parameters:
//   - plane: the index of the plane.
//   - y: the index of the missing row.
//   - width, height: the size of the plane.
//   - depth: the number of bits in a value.
//   - second: refer to [deinterlacer.draw].
func (d *deinterlacer) collect(plane, y, width, height, depth int, second bool) *fieldRows {
	frames := [3]*avutil.Frame{d.previous, d.current, d.next}
	row := func(index, y int) []uint16 {
		frame := frames[index]
		if depth > 8 {
			return pixels.PlaneRow[uint16](frame, plane, y, width)
		}
		slot := y % rowSlots
		converted := d.buffer[(1+index*rowSlots+slot)*width:][:width]
		if d.converted[index][slot] != y {
			d.converted[index][slot] = y
			widen.Best(converted, pixels.PlaneRow[uint8](frame, plane, y, width))
		}
		return converted
	}
	d.rows = fieldRows{y: y, height: height, limit: 1<<depth - 1, last: d.rows.last}
	r := &d.rows
	above, below := y-1, y+1
	if y == 0 {
		above = below
	} else if below == height {
		below = above
	}
	for i := range frames {
		r.above[i], r.below[i] = row(i, above), row(i, below)
	}
	firstField := 0
	if second {
		firstField = 1
	}
	for i := range r.same {
		for j := range r.same[i] {
			if at := y + 2*j - 4; at >= 0 && at < height {
				r.same[i][j] = row(firstField+i, at)
			}
		}
	}
	r.farAbove, r.farBelow = r.below[1], r.above[1]
	if y > 2 {
		r.farAbove = row(1, y-3)
	}
	if y+3 < height {
		r.farBelow = row(1, y+3)
	}
	return r
}

// vectorLimit is the largest value for the functions with vectors. They use signed numbers with 16 bits.
const vectorLimit = 1<<12 - 1

// spanFilter calculates a part of a row.
//
// Parameters:
//   - dst: the row.
//   - r: the rows near it.
//   - first, last: the first value, and the index after the last value.
//   - spatial: compare the result with the rows of the same field.
type spanFilter func(dst []uint16, r *fieldRows, first, last int, spatial bool)

// bounds has the range that the values near a missing value permit.
type bounds struct {
	above, below int // The values in the rows above and below.
	middle       int // The mean value of the previous and the next field.
	change       int // The change from the previous field to the next one.
	difference   int // The largest permitted distance to the value middle.
}

// bounds calculates the range for a value.
//
// Parameters:
//   - x: the position in the row.
func (r *fieldRows) bounds(x int) bounds {
	above, below := int(r.above[1][x]), int(r.below[1][x])
	first, second := int(r.same[0][2][x]), int(r.same[1][2][x])
	b := bounds{above: above, below: below, middle: (first + second) >> 1, change: distance(first, second)}
	before := (distance(int(r.above[0][x]), above) + distance(int(r.below[0][x]), below)) >> 1
	after := (distance(int(r.above[2][x]), above) + distance(int(r.below[2][x]), below)) >> 1
	b.difference = max(b.change>>1, before, after)
	return b
}

// checkSpatial increases the range if the rows of the same field have a different direction.
//
// Parameters:
//   - r: the rows.
//   - x: the position in the row.
func (b *bounds) checkSpatial(r *fieldRows, x int) {
	above := (int(r.same[0][1][x])+int(r.same[1][1][x]))>>1 - b.above
	below := (int(r.same[0][3][x])+int(r.same[1][3][x]))>>1 - b.below
	toAbove, toBelow := b.middle-b.above, b.middle-b.below
	high := max(toBelow, toAbove, min(above, below))
	low := min(toBelow, toAbove, max(above, below))
	b.difference = max(b.difference, low, -high)
}

// clip limits a value to the range.
//
// Parameters:
//   - v: the value.
func (b *bounds) clip(v int) int {
	return max(min(v, b.middle+b.difference), b.middle-b.difference)
}

// yadif finds the direction of an edge in the picture and uses the mean value along this direction.
type yadif struct {
	noSpatial bool // Do not compare a value with the rows of the same field.
}

// checkSize implements rowFilter.
func (yadif) checkSize(in *avfilter.Link) error {
	if in.Width < 3 || in.Height < 3 {
		return errors.New("the picture must have a minimum of 3 columns and 3 rows")
	}
	return nil
}

// yadifMiddle calculates the values that have three values on each side.
var yadifMiddle = kernel.New[spanFilter](yadifMiddlePlain)

// filterRow implements rowFilter.
func (f yadif) filterRow(dst []uint16, r *fieldRows) {
	spatial := !f.noSpatial && r.y != 1 && r.y+2 != r.height
	if r.y == 0 {
		useTwice(r, 3, 1)
	} else if r.y+1 == r.height {
		useTwice(r, 1, 3)
	}
	edge := min(3, len(dst))
	yadifEdge(dst, r, 0, edge, spatial)
	end := max(edge, len(dst)-3)
	if r.limit > vectorLimit {
		yadifMiddlePlain(dst, r, edge, end, spatial)
	} else {
		yadifMiddle.Best(dst, r, edge, end, spatial)
	}
	yadifEdge(dst, r, end, len(dst), spatial)
}

// useTwice uses a row on one side of the missing row also for the other side.
//
// Parameters:
//   - r: the rows.
//   - from, to: the indexes in the field same.
func useTwice(r *fieldRows, from, to int) {
	r.same[0][to], r.same[1][to] = r.same[0][from], r.same[1][from]
}

// yadifEdge calculates the values at the left and the right edge of the picture. It uses the mean value of the rows above
// and below.
//
// Parameters: refer to [spanFilter].
func yadifEdge(dst []uint16, r *fieldRows, first, last int, spatial bool) {
	for x := first; x < last; x++ {
		b := r.bounds(x)
		if spatial {
			b.checkSpatial(r, x)
		}
		dst[x] = uint16(b.clip((b.above + b.below) >> 1))
	}
}

// yadifMiddlePlain is the plain version of [yadifMiddle].
//
// Parameters: refer to [spanFilter].
func yadifMiddlePlain(dst []uint16, r *fieldRows, first, last int, spatial bool) {
	above, below := r.above[1], r.below[1]
	for x := first; x < last; x++ {
		b := r.bounds(x)
		best := edgeScore(above, below, x, 0) - 1
		prediction := (b.above + b.below) >> 1
		for _, sign := range [2]int{-1, 1} {
			// The steeper direction is possible only if the first one is better than all directions before it.
			for shift := sign; shift != 3*sign; shift += sign {
				score := edgeScore(above, below, x, shift)
				if score >= best {
					break
				}
				best = score
				prediction = (int(above[x+shift]) + int(below[x-shift])) >> 1
			}
		}
		if spatial {
			b.checkSpatial(r, x)
		}
		dst[x] = uint16(b.clip(prediction))
	}
}

// edgeScore compares three values above a position with three values below it. The result is small if the picture has an
// edge in this direction.
//
// Parameters:
//   - above, below: the rows.
//   - x: the position.
//   - shift: the direction. It is the distance from x to the center of the values above.
func edgeScore(above, below []uint16, x, shift int) int {
	a, b := above[x+shift-1:][:3], below[x-shift-1:][:3]
	return distance(int(a[0]), int(b[0])) + distance(int(a[1]), int(b[1])) + distance(int(a[2]), int(b[2]))
}

// bwdif uses filters with more rows. The factors are from the publication PH-2071 of the BBC.
type bwdif struct{}

// These are the factors of the filter. They have 13 bits after the binary point.
const (
	bwdifLow0, bwdifLow1               = 4309, 213        // For the current field, together with the next factors.
	bwdifHigh0, bwdifHigh1, bwdifHigh2 = 5570, 3801, 1016 // For the previous and the next field. They have 2 bits more.
	bwdifSpatial0, bwdifSpatial1       = 5077, 981        // For the current field alone.
)

// checkSize implements rowFilter.
func (bwdif) checkSize(in *avfilter.Link) error {
	d := in.PixelFormat.Descriptor()
	if (in.Width+1<<d.ChromaShiftX-1)>>d.ChromaShiftX < 3 || d.PlaneHeight(1, in.Height) < 4 {
		return errors.New("the planes must have a minimum of 3 columns and 4 rows")
	}
	return nil
}

// bwdifMiddle calculates the values of a row that is not near the edge of the picture.
var bwdifMiddle = kernel.New[spanFilter](bwdifMiddlePlain)

// filterRow implements rowFilter.
func (bwdif) filterRow(dst []uint16, r *fieldRows) {
	switch {
	case r.last:
		for x := range dst {
			near, far := int(r.above[1][x])+int(r.below[1][x]), int(r.farAbove[x])+int(r.farBelow[x])
			dst[x] = uint16(min(max((bwdifSpatial0*near-bwdifSpatial1*far)>>13, 0), r.limit))
		}
	case r.y < 4 || r.y+5 > r.height:
		for x := range dst {
			b := r.bounds(x)
			if b.difference != 0 && r.y >= 2 && r.y+3 <= r.height {
				b.checkSpatial(r, x)
			}
			dst[x] = uint16(b.clip((b.above + b.below) >> 1))
		}
	case r.limit > vectorLimit:
		bwdifMiddlePlain(dst, r, 0, len(dst), true)
	default:
		bwdifMiddle.Best(dst, r, 0, len(dst), true)
	}
}

// bwdifMiddlePlain is the plain version of [bwdifMiddle].
//
// Parameters: refer to [spanFilter]. The function always does the comparison.
func bwdifMiddlePlain(dst []uint16, r *fieldRows, first, last int, _ bool) {
	for x := first; x < last; x++ {
		b := r.bounds(x)
		if b.difference == 0 {
			dst[x] = uint16(b.middle)
			continue
		}
		b.checkSpatial(r, x)
		near, far := b.above+b.below, int(r.farAbove[x])+int(r.farBelow[x])
		var v int
		if distance(b.above, b.below) > b.change {
			var sums [3]int // The sums of the values at the distances 0, 2 and 4 in the other fields.
			for _, rows := range r.same {
				sums[0] += int(rows[2][x])
				sums[1] += int(rows[1][x]) + int(rows[3][x])
				sums[2] += int(rows[0][x]) + int(rows[4][x])
			}
			v = (bwdifHigh0*sums[0]-bwdifHigh1*sums[1]+bwdifHigh2*sums[2])>>2 + bwdifLow0*near - bwdifLow1*far
		} else {
			v = bwdifSpatial0*near - bwdifSpatial1*far
		}
		dst[x] = uint16(min(max(b.clip(v>>13), 0), r.limit))
	}
}

// distance returns the difference of two numbers without the sign.
//
// Parameters:
//   - a, b: the numbers.
func distance[T int | int32](a, b T) T { return max(a-b, b-a) }
