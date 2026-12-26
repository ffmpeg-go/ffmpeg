// a filter that makes drawings two times larger
// Copyright (c) 2010 Niel van der Westhuizen <nielkie@gmail.com>
// Copyright (c) 2002 A'rpi
// Copyright (c) 1997-2001 ZSNES Team ( zsknight@zsnes.com / _demo_@zsnes.com )
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from libavfilter/vf_super2xsai.c in FFmpeg 9.1.

package picture

import (
	"encoding/binary"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "super2xsai", Description: "Scale the input by 2x using the Super2xSaI pixel art algorithm.",
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, _ *avutil.Options) (avfilter.Filter, error) {
			return &pixelArtScaler{FormatFilter: pixels.NewFormatFilter(c, "rgba bgra argb abgr rgb24 bgr24 "+
				"rgb565be bgr565be rgb555be bgr555be rgb565le bgr565le rgb555le bgr555le")}, nil
		},
	})
}

// pixelArtScaler makes a picture two times larger. It keeps the lines in drawings sharp.
type pixelArtScaler struct {
	pixels.FormatFilter
	colorMean
	load    func(src []byte, colors []uint32)
	store   func(dst []byte, colors []uint32)
	rows    [4][]uint32 // Rows of the input. Each row has one more pixel at the start and two more at the end.
	loaded  [4]int      // The indexes of these rows.
	doubled [2][]uint32 // Two rows of the output.
}

// colorMean calculates the mean values of complete pixels. The masks select the bits of each component that a division keeps.
type colorMean struct {
	half, halfRest       uint32 // The masks for a division by 2.
	quarter, quarterRest uint32 // The masks for a division by 4.
}

// two returns the mean value of two pixels.
//
// Parameters:
//   - a, b: the pixels.
func (m *colorMean) two(a, b uint32) uint32 { return a&m.half>>1 + b&m.half>>1 + a&b&m.halfRest }

// four returns the mean value of three equal pixels and a different one.
//
// Parameters:
//   - a: the color of the three pixels.
//   - b: the other pixel.
func (m *colorMean) four(a, b uint32) uint32 {
	return a&m.quarter>>2*3 + b&m.quarter>>2 + (a&m.quarterRest*3+b&m.quarterRest)>>2&m.quarterRest
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (s *pixelArtScaler) ConfigureInput(in *avfilter.Link) error {
	d := in.PixelFormat.Descriptor()
	switch step := d.Component[0].Step; {
	case step == 4:
		s.load, s.store = loadColors4, storeColors4
	case step == 3:
		s.load, s.store = loadColors3, storeColors3
	case strings.HasSuffix(d.Name, "be"):
		s.load, s.store = loadColorsBigEndian, storeColorsBigEndian
	default:
		s.load, s.store = loadColors2, storeColors2
	}
	switch {
	case strings.Contains(d.Name, "565"):
		s.colorMean = colorMean{0xf7de, 0x0821, 0xe79c, 0x1863}
	case strings.Contains(d.Name, "555"):
		s.colorMean = colorMean{0x7bde, 0x0421, 0x739c, 0x0c63}
	default:
		s.colorMean = colorMean{0xfefefefe, 0x01010101, 0xfcfcfcfc, 0x03030303}
	}
	for i := range s.rows {
		s.rows[i] = make([]uint32, in.Width+3)
	}
	for i := range s.doubled {
		s.doubled[i] = make([]uint32, 2*in.Width)
	}
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (s *pixelArtScaler) ConfigureOutput(out *avfilter.Link) error {
	in := s.Context.Inputs[0]
	out.Width, out.Height = 2*in.Width, 2*in.Height
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (s *pixelArtScaler) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Draw(s.Context, frame, func(out *avutil.Frame) {
		src, dst := pixels.PlaneRows(frame)[0], pixels.PlaneRows(out)[0]
		s.loaded = [4]int{-1, -1, -1, -1}
		for y := range frame.Height {
			var rows [4][]uint32
			for i := range rows {
				rows[i] = s.row(src, min(max(y+i-1, 0), frame.Height-1))
			}
			s.double(rows)
			for i, colors := range s.doubled {
				s.store(dst.Row(2*y+i), colors)
			}
		}
	})
}

// row returns a row of the input with the additional pixels.
//
// Parameters:
//   - src: the picture.
//   - y: the index of the row.
func (s *pixelArtScaler) row(src pixels.RowSet, y int) []uint32 {
	row := s.rows[y%len(s.rows)]
	if s.loaded[y%len(s.rows)] != y {
		s.loaded[y%len(s.rows)] = y
		width := len(row) - 3
		s.load(src.Row(y), row[1:][:width])
		row[0], row[width+1], row[width+2] = row[1], row[width], row[width]
	}
	return row
}

// nearer tells which one of two colors is more frequent in a pair of pixels. A positive result is for the color a.
//
// Parameters:
//   - a, b: the two colors.
//   - c, d: the pixels.
func nearer(a, b, c, d uint32) int {
	result := 0
	if a != c || a != d {
		result++
	}
	if b != c || b != d {
		result--
	}
	return result
}

// double calculates two rows of the output.
//
// Parameters:
//   - rows: the row above, the row to change, and the two rows below.
func (s *pixelArtScaler) double(rows [4][]uint32) {
	top, bottom := s.doubled[0], s.doubled[1]
	for x := range len(rows[0]) - 3 {
		// The pixel is c[1][1].
		c := [4]*[4]uint32{(*[4]uint32)(rows[0][x:]), (*[4]uint32)(rows[1][x:]), (*[4]uint32)(rows[2][x:]), (*[4]uint32)(rows[3][x:])}
		pixel, right, below, across := c[1][1], c[1][2], c[2][1], c[2][2]

		var upper, lower uint32 // The pixels on the right side.
		switch falling, rising := pixel == across, below == right; {
		case rising && !falling:
			upper, lower = below, below
		case falling && !rising:
			upper, lower = pixel, pixel
		case falling && rising:
			r := nearer(right, pixel, c[1][0], c[3][1]) + nearer(right, pixel, c[2][0], c[0][1]) +
				nearer(right, pixel, c[3][2], c[2][3]) + nearer(right, pixel, c[0][2], c[1][3])
			switch {
			case r > 0:
				upper = right
			case r < 0:
				upper = pixel
			default:
				upper = s.two(pixel, right)
			}
			lower = upper
		default:
			switch {
			case right == across && across == c[3][1] && below != c[3][2] && across != c[3][0]:
				lower = s.four(across, below)
			case pixel == below && below == c[3][2] && c[3][1] != across && below != c[3][3]:
				lower = s.four(below, across)
			default:
				lower = s.two(below, across)
			}
			switch {
			case right == across && right == c[0][1] && pixel != c[0][2] && right != c[0][0]:
				upper = s.four(right, pixel)
			case pixel == below && pixel == c[0][2] && c[0][1] != right && pixel != c[0][3]:
				upper = s.four(pixel, right)
			default:
				upper = s.two(pixel, right)
			}
		}

		left := [2]uint32{pixel, below}
		if pixel == across && below != right && c[1][0] == pixel && pixel != c[3][2] ||
			pixel == c[2][0] && right == pixel && c[1][0] != below && pixel != c[3][0] {
			left[1] = s.two(below, pixel)
		}
		if below == right && pixel != across && c[2][0] == below && below != c[0][2] ||
			c[1][0] == below && across == below && c[2][0] != pixel && below != c[0][0] {
			left[0] = s.two(below, pixel)
		}
		top[2*x], top[2*x+1], bottom[2*x], bottom[2*x+1] = left[0], upper, left[1], lower
	}
}

// loadColors4 reads pixels of 4 bytes.
//
// Parameters:
//   - src: the row.
//   - colors: receives the pixels.
func loadColors4(src []byte, colors []uint32) { copy(colors, avutil.View[uint32](src)) }

// storeColors4 writes pixels of 4 bytes.
//
// Parameters:
//   - dst: the row.
//   - colors: the pixels.
func storeColors4(dst []byte, colors []uint32) { copy(avutil.View[uint32](dst), colors) }

// loadColors3 reads pixels of 3 bytes. Refer to [loadColors4].
func loadColors3(src []byte, colors []uint32) {
	for i := range colors {
		p := src[3*i:][:3]
		colors[i] = uint32(p[0]) | uint32(p[1])<<8 | uint32(p[2])<<16
	}
}

// storeColors3 writes pixels of 3 bytes. Refer to [storeColors4].
func storeColors3(dst []byte, colors []uint32) {
	for i, c := range colors {
		p := dst[3*i:][:3]
		p[0], p[1], p[2] = byte(c), byte(c>>8), byte(c>>16)
	}
}

// loadColors2 reads pixels of 2 bytes. Refer to [loadColors4].
func loadColors2(src []byte, colors []uint32) {
	for i := range colors {
		colors[i] = uint32(binary.LittleEndian.Uint16(src[2*i:]))
	}
}

// storeColors2 writes pixels of 2 bytes. Refer to [storeColors4].
func storeColors2(dst []byte, colors []uint32) {
	for i, c := range colors {
		binary.LittleEndian.PutUint16(dst[2*i:], uint16(c))
	}
}

// loadColorsBigEndian reads pixels of 2 bytes. Refer to [loadColors4].
func loadColorsBigEndian(src []byte, colors []uint32) {
	for i := range colors {
		colors[i] = uint32(binary.BigEndian.Uint16(src[2*i:]))
	}
}

// storeColorsBigEndian writes pixels of 2 bytes. As in FFmpeg, the two pixels of each pair change their positions. Refer to
// [storeColors4].
func storeColorsBigEndian(dst []byte, colors []uint32) {
	for i, c := range colors {
		binary.BigEndian.PutUint16(dst[2*(i^1):], uint16(c))
	}
}
