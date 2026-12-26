// The filter codecview.
// Copyright (c) 2002-2004 Michael Niedermayer
// Copyright (c) 2014 Clément Bœsch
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

// Ported to Go from libavfilter/vf_codecview.c in FFmpeg 9.1.

package picture

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// These are the vectors that the option mv of the filter codecview selects.
const (
	showPredicted     = 1 << iota // The vectors of P-frames.
	showBidirectional             // The vectors from the past of B-frames.
	showBackward                  // The vectors from the future of B-frames.
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "codecview", Description: "Visualize information about some codecs.", Options: []string{"mv", "qp", "mv_type", "frame_type", "block"},
		Aliases: map[string]string{"mvt": "mv_type", "ft": "frame_type"},
		Inputs:  avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			types := map[string]int{"if": 1, "pf": 2, "bf": 4}
			return &codecView{
				FormatFilter: pixels.NewFormatFilter(c, "yuv420p"),
				vectors:      avutil.Flags(o, "mv", 0, map[string]int{"pf": showPredicted, "bf": showBidirectional, "bb": showBackward}),
				quantizers:   o.Bool("qp", false),
				directions:   avutil.Flags(o, "mv_type", 0, map[string]int{"fp": 1, "bp": 2}),
				types:        avutil.Flags(o, "frame_type", 0, types),
				blocks:       o.Bool("block", false),
			}, nil
		},
	})
}

// codecView draws information from the decoder on the pictures.
type codecView struct {
	pixels.FormatFilter
	vectors            int  // The vectors to show for each type of frames.
	directions         int  // The directions of the vectors to show. If this is not zero, the filter does not use the field vectors.
	types              int  // The types of the frames to show with the field directions, or 0 for all frames.
	quantizers, blocks bool // Show the quantizers as colors, and the edges of the blocks.
}

// FilterFrame implements [avfilter.FrameFilter].
func (v *codecView) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	parameters, found := avutil.FindFrameData[*avutil.EncodingParameters](frame.SideData)
	var quantizers []int8
	if found && v.quantizers {
		var err error
		if quantizers, err = parameters.Quantizers(frame.Width, frame.Height); err != nil {
			frame.Release()
			return err
		}
	}
	vectors, moves := avutil.FindFrameData[*avutil.MotionVectors](frame.SideData)
	return pixels.Edit(v.Context, frame, func(frame *avutil.Frame) {
		if quantizers != nil {
			showQuantizers(frame, quantizers, parameters.Type)
		}
		canvas := lineCanvas{frame.Data[0], frame.Linesize[0], frame.Width, frame.Height}
		if found && v.blocks {
			for _, b := range parameters.Blocks {
				canvas.rectangle(max(b.Left, 0), max(b.Top, 0), min(b.Left+b.Width, frame.Width), min(b.Top+b.Height, frame.Height), 100)
			}
		}
		if moves {
			for _, m := range vectors.Vectors {
				if v.shows(frame.Picture, m.Future) {
					from, to := position{m.FromX, m.FromY}, position{m.ToX, m.ToY}
					if m.Future {
						from, to = to, from
					}
					canvas.arrow(to, from, 100)
				}
			}
		}
	})
}

// shows tells if the options select a vector.
//
// Parameters:
//   - picture: the type of the frame.
//   - future: the vector is from a future frame.
func (v *codecView) shows(picture avutil.PictureType, future bool) bool {
	kind, direction := 0, 1
	switch picture {
	case avutil.PictureI:
		kind = 1
	case avutil.PictureP:
		kind = 2
	case avutil.PictureB:
		kind = 4
	}
	if future {
		direction = 2
	}
	if v.directions != 0 {
		// A P-frame has no vectors from the future.
		return v.directions&direction != 0 && (v.types == 0 || v.types&kind != 0 && !(kind == 2 && future))
	}
	switch {
	case kind == 2 && !future:
		return v.vectors&showPredicted != 0
	case kind == 4 && !future:
		return v.vectors&showBidirectional != 0
	case kind == 4:
		return v.vectors&showBackward != 0
	}
	return false
}

// showQuantizers replaces the colors with the quantizers.
//
// Parameters:
//   - frame: the frame.
//   - quantizers: the quantizer of each block of 16x16 pixels.
//   - kind: the scale of the quantizers.
func showQuantizers(frame *avutil.Frame, quantizers []int8, kind avutil.QuantizerType) {
	columns := (frame.Width + 15) / 16
	for plane := 1; plane < 3; plane++ {
		width, height := pixels.PlaneSize(frame, plane)
		for y := range height {
			for x, row := 0, pixels.PlaneRow[uint8](frame, plane, y, width); x < width; x++ {
				quantizer := int(quantizers[y/8*columns+x/8])
				if kind == avutil.QuantizerMPEG2 {
					quantizer >>= 1
				}
				row[x] = uint8(quantizer * 128 / 31)
			}
		}
	}
}

// lineCanvas draws lines on a plane with 8 bits. The lines make the picture brighter.
type lineCanvas struct {
	data          []uint8
	stride        int
	width, height int
}

// rectangle draws the edges of a rectangle.
//
// Parameters:
//   - left, top, right, bottom: the edges. The function draws nothing if the rectangle is empty.
//   - color: the color of the lines.
func (c *lineCanvas) rectangle(left, top, right, bottom int, color uint8) {
	if left >= right || top >= bottom {
		return
	}
	for x := left; x < right; x++ {
		c.data[top*c.stride+x] = color
	}
	for y := top; y < bottom; y++ {
		c.data[y*c.stride+left], c.data[y*c.stride+right-1] = color, color
	}
}

// arrow draws an arrow.
//
// Parameters:
//   - tip, tail: the ends of the arrow.
//   - color: the change of the brightness.
func (c *lineCanvas) arrow(tip, tail position, color int) {
	limit := func(p position) position {
		return position{min(max(p.x, -100), c.width+100), min(max(p.y, -100), c.height+100)}
	}
	tip, tail = limit(tip), limit(tail)
	d := tail.subtract(tip)
	if d.x*d.x+d.y*d.y > 3*3 {
		r := position{d.x + d.y, d.y - d.x}
		length := int(math.Sqrt(float64((r.x*r.x + r.y*r.y) << 8)))
		r = position{roundedDivision(r.x*(3<<4), length), roundedDivision(r.y*(3<<4), length)}
		c.line(tip, tip.add(r), color)
		c.line(tip, position{tip.x - r.y, tip.y + r.x}, color)
	}
	c.line(tip, tail, color)
}

// roundedDivision returns the integer that is the nearest to a quotient.
//
// Parameters:
//   - a, b: the two numbers. The divisor b is positive.
func roundedDivision(a, b int) int {
	if a < 0 {
		return (a - b/2) / b
	}
	return (a + b/2) / b
}

// line draws a line. Each step changes two pixels, thus the line is smooth.
//
// Parameters:
//   - start, end: the ends of the line. The function removes the part that is not in the picture.
//   - color: the change of the brightness.
func (c *lineCanvas) line(start, end position, color int) {
	if clipLine(&start.x, &start.y, &end.x, &end.y, c.width-1) || clipLine(&start.y, &start.x, &end.y, &end.x, c.height-1) {
		return
	}
	limit := func(p position) position {
		return position{min(max(p.x, 0), c.width-1), min(max(p.y, 0), c.height-1)}
	}
	start, end = limit(start), limit(end)
	c.data[start.y*c.stride+start.x] += uint8(color)
	// The line has one step for each pixel in the direction with the larger distance.
	d := end.subtract(start)
	along, across := 1, c.stride
	steps, distance := d.x, d.y
	if max(d.x, -d.x) <= max(d.y, -d.y) {
		along, across, steps, distance = across, along, d.y, d.x
	}
	if steps < 0 {
		start, steps, distance = end, -steps, -distance
	}
	slope := 0
	if steps != 0 {
		slope = distance * (1 << 16) / steps
	}
	first := start.y*c.stride + start.x
	for i := range steps + 1 {
		at, part := first+i*along+(i*slope>>16)*across, i*slope&0xffff
		c.data[at] += uint8(color * (0x10000 - part) >> 16)
		if part != 0 {
			c.data[at+across] += uint8(color * part >> 16)
		}
	}
}

// clipLine removes the parts of a line that are smaller than zero or larger than a limit in one direction. It returns true if nothing is
// left.
//
// Parameters:
//   - startX, startY, endX, endY: the ends of the line. The function changes them.
//   - limit: the largest value in the direction x.
func clipLine(startX, startY, endX, endY *int, limit int) bool {
	if *startX > *endX {
		return clipLine(endX, endY, startX, startY, limit)
	}
	if *startX < 0 {
		if *endX < 0 {
			return true
		}
		*startY = *endY + (*startY-*endY)**endX/(*endX-*startX)
		*startX = 0
	}
	if *endX > limit {
		if *startX > limit {
			return true
		}
		*endY = *startY + (*endY-*startY)*(limit-*startX)/(*endX-*startX)
		*endX = limit
	}
	return false
}
