// a filter that removes a logo
// Copyright (c) 2005 Robert Edele <yartrebo@earthlink.net>
// Copyright (c) 2012 Stefano Sabatini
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

// Ported to Go from libavfilter/vf_removelogo.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
	"github.com/avsuite-go/ffmpeg/internal/stillimage"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "removelogo", Description: "Remove a TV logo based on a mask image.", Options: []string{"filename"},
		Aliases: map[string]string{"f": "filename"}, Timeline: avfilter.GenericTimeline,
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads, New: newLogoRemover,
	})
}

// logoRemover replaces the pixels of a logo with the mean of the pixels around the logo.
type logoRemover struct {
	pixels.FormatFilter
	width, height int
	masks         [2]logoMask // The masks for the luma plane and for the chroma planes.
	circles       [256][]int  // Refer to circle.
}

// newLogoRemover makes the filter.
func newLogoRemover(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	name := o.String("filename", "")
	if name == "" {
		return nil, errors.New("the option filename is necessary")
	}
	source, err := stillimage.Load(name)
	if err != nil {
		return nil, err
	}
	defer source.Release()
	picture, err := stillimage.Scale(source, avutil.PixelFormatGRAY8, source.Width, source.Height)
	if err != nil {
		return nil, err
	}
	defer picture.Release()
	r := &logoRemover{FormatFilter: pixels.NewFormatFilter(c, "yuv420p"), width: picture.Width, height: picture.Height}
	rows := pixels.PlaneRows(picture)[0]
	luma := newLogoMask(r.width, r.height, func(x, y int) bool { return rows.Row(y)[x] > 16 })
	r.masks[0] = luma
	r.masks[1] = newLogoMask(r.width/2, r.height/2, func(x, y int) bool {
		at := 2 * (y*r.width + x)
		return luma.sizes[at]|luma.sizes[at+1]|luma.sizes[at+r.width]|luma.sizes[at+r.width+1] != 0
	})
	return r, nil
}

// circle returns the first column of a filled circle for each of its rows. The circle is symmetrical, and column 0 is the
// column at its left side.
//
// Parameters:
//   - radius: the radius.
func (r *logoRemover) circle(radius int) []int {
	if r.circles[radius] == nil {
		starts := make([]int, 2*radius+1)
		for y := range starts {
			for (starts[y]-radius)*(starts[y]-radius)+(y-radius)*(y-radius) > radius*radius {
				starts[y]++
			}
		}
		r.circles[radius] = starts
	}
	return r.circles[radius]
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (r *logoRemover) ConfigureInput(in *avfilter.Link) error {
	if in.Width != r.width || in.Height != r.height {
		return fmt.Errorf("the size %dx%d of the mask is not the size %dx%d of the video", r.width, r.height, in.Width, in.Height)
	}
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (r *logoRemover) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Edit(r.Context, frame, func(frame *avutil.Frame) {
		for p, rows := range pixels.PlaneRows(frame) {
			r.repair(rows, &r.masks[min(p, 1)])
		}
	})
}

// repair removes the logo from a plane.
//
// Parameters:
//   - rows: the plane.
//   - mask: the mask.
func (r *logoRemover) repair(rows pixels.RowSet, mask *logoMask) {
	mask.addRows(rows)
	stride := mask.width + 1
	for y := mask.top; y < mask.bottom; y++ {
		line := rows.Row(y)
		for x, size := range mask.sizes[y*mask.width:][:mask.width] {
			if size == 0 {
				continue
			}
			radius := int(size)
			left, top := max(0, x-radius), max(0, y-radius)
			// FFmpeg moves the circle into the picture if a part of it is outside.
			sum, count := uint32(0), uint32(0)
			for i, start := range r.circle(radius)[:min(mask.height-1, y+radius)-top+1] {
				first, last := left+start, min(left+2*radius-start, x+radius, mask.width-1)+1
				if first >= last {
					continue
				}
				at := (top + i) * stride
				sum += mask.sums[at+last] - mask.sums[at+first]
				count += mask.counts[at+last] - mask.counts[at+first]
			}
			line[x] = 255
			if count > 0 {
				line[x] = uint8((sum + count/2) / count)
			}
		}
	}
}

// logoMask describes the pixels of a logo in a plane.
type logoMask struct {
	width, height int
	sizes         []byte // The radius of the circle for each pixel in the logo. It is 0 for the other pixels.
	top, bottom   int    // The rows with the logo.
	first, end    int    // The rows that the circles use.
	// These tables have one more column than the plane. An element is the sum for all pixels before it in the row that are not
	// in the logo. Thus the sum for a part of a row is the difference between two elements.
	counts, sums []uint32
}

// newLogoMask makes a mask.
//
// Parameters:
//   - width, height: the size.
//   - inside: tells if a pixel is in the logo.
func newLogoMask(width, height int, inside func(x, y int) bool) logoMask {
	m := logoMask{
		width: width, height: height, sizes: make([]byte, width*height), top: height,
		counts: make([]uint32, (width+1)*height), sums: make([]uint32, (width+1)*height),
	}
	for y := range height {
		for x := range width {
			if inside(x, y) {
				m.sizes[y*width+x] = 1
				m.top, m.bottom = min(m.top, y), y+1
			}
			m.counts[y*(width+1)+x+1] = m.counts[y*(width+1)+x] + 1 - uint32(m.sizes[y*width+x])
		}
	}
	m.measure()
	largest := 0
	for _, size := range m.sizes {
		largest = max(largest, int(size))
	}
	m.first, m.end = max(0, m.top-largest), min(height, m.bottom+largest)
	return m
}

// measure replaces the values in the logo with the distance to its edge. Then it makes them larger by a quarter, because
// larger circles give a more stable picture.
func (m *logoMask) measure() {
	for pass, changed := 1, true; changed; pass++ {
		changed = false
		for y := max(m.top, 1); y < min(m.bottom, m.height-1); y++ {
			at := y * m.width
			for x := at + 1; x < at+m.width-1; x++ {
				if int(min(m.sizes[x], m.sizes[x-1], m.sizes[x+1], m.sizes[x-m.width], m.sizes[x+m.width])) >= pass {
					m.sizes[x]++
					changed = true
				}
			}
		}
	}
	for y := 1; y < m.height-1; y++ {
		line := m.sizes[y*m.width:][:m.width]
		for x := 1; x < m.width-1; x++ {
			line[x] += line[x] >> 2
		}
	}
}

// addRows calculates the sums for a plane.
//
// Parameters:
//   - rows: the plane.
func (m *logoMask) addRows(rows pixels.RowSet) {
	for y := m.first; y < m.end; y++ {
		line, sizes, sums := rows.Row(y)[:m.width], m.sizes[y*m.width:][:m.width], m.sums[y*(m.width+1)+1:][:m.width]
		sum := uint32(0)
		for x, v := range line {
			if sizes[x] == 0 {
				sum += uint32(v)
			}
			sums[x] = sum
		}
	}
}
