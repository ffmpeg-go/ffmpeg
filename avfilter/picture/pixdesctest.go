// The filter pixdesctest.
// Copyright (c) 2009 Stefano Sabatini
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

// Ported to Go from libavfilter/vf_pixdesctest.c in FFmpeg 9.1.

package picture

import (
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "pixdesctest", Description: "Test pixel format definitions.", Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, _ *avutil.Options) (avfilter.Filter, error) {
			return &descriptorTest{context: c}, nil
		},
	})
}

// descriptorTest copies only the bits that the descriptor of the pixel format shows. The other bits become zero. Thus the picture is
// different if the descriptor is not correct.
type descriptorTest struct {
	context *avfilter.Context
	masks   [][]byte // For each plane, a row in which only the used bits are set.
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (t *descriptorTest) ConfigureOutput(*avfilter.Link) error {
	in := t.context.Inputs[0]
	d := in.PixelFormat.Descriptor()
	widths, err := avutil.ImageLinesizes(in.PixelFormat, in.Width)
	if err != nil {
		return err
	}
	t.masks = make([][]byte, d.Planes())
	for i := range t.masks {
		t.masks[i] = make([]byte, widths[i])
	}
	if d.Flags&avutil.PixelPalette != 0 {
		for i := range t.masks[1:] {
			t.masks[i+1] = nil // The filter copies the palette.
		}
	}
	for i, c := range d.Component {
		width := in.Width
		if i == 1 || i == 2 {
			width = (width + 1<<d.ChromaShiftX - 1) >> d.ChromaShiftX
		}
		if c.Depth > 0 {
			markBits(t.masks[c.Plane], c, d.Flags, width)
		}
	}
	return nil
}

// markBits sets the bits of a component in a row.
//
// Parameters:
//   - row: the row.
//   - c: the component.
//   - flags: the properties of the pixel format.
//   - count: the number of values.
func markBits(row []byte, c avutil.PixelComponent, flags avutil.PixelFlags, count int) {
	for x := range count {
		at := x*c.Step + c.Offset
		if flags&avutil.PixelBitstream != 0 {
			for bit := at; bit < at+c.Depth; bit++ {
				row[bit/8] |= 0x80 >> (bit % 8)
			}
			continue
		}
		mask, size := uint32((1<<c.Depth-1)<<c.Shift), 1
		if used := c.Shift + c.Depth; used > 16 {
			size = 4
		} else if used > 8 {
			size = 2
		} else if flags&avutil.PixelBigEndian != 0 {
			at++ // The value is in the second byte of a word.
		}
		for i := range size {
			shift := 8 * i
			if flags&avutil.PixelBigEndian != 0 {
				shift = 8 * (size - 1 - i)
			}
			row[at+i] |= byte(mask >> shift)
		}
	}
}

// FilterFrame implements [avfilter.FrameFilter].
func (t *descriptorTest) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Edit(t.context, frame, func(frame *avutil.Frame) {
		for i, rows := range pixels.PlaneRows(frame) {
			mask := t.masks[i]
			for y := 0; y < rows.Height && mask != nil; y++ {
				for x, row := 0, rows.Row(y); x < len(row); x++ {
					row[x] &= mask[x]
				}
			}
		}
	})
}
